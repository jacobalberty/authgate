package main

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"sync"
)

// Results of the Squid external ACL helper protocol.
const (
	resultMatch   = "OK"
	resultNoMatch = "ERR"
	// resultBroken means the request could not be evaluated. Squid does not
	// cache it and stops evaluating the access rules without allowing the
	// request. ERR would instead skip the rule, which makes deny rules fail
	// open.
	resultBroken = "BH"
)

var (
	errMalformed        = errors.New(`malformed request, expected "<group> <ip>"; if external_acl_type sets concurrency=, set "concurrency" to the same number in the config`)
	errMalformedChannel = errors.New(`malformed request, expected "<channel> <group> <ip>"; with "concurrency" set in the config, external_acl_type must set concurrency= to the same number`)
	errEscape           = errors.New("invalid URL escape in group name")
)

// directory is implemented by peers.Directory.
type directory interface {
	Lookup(group, ip []byte) (member, done bool, err error)
	Wait(group, ip []byte) (bool, error)
}

type helper struct {
	dir directory
	// concurrent means that each request starts with a channel ID, and that
	// replies may be sent in any order.
	concurrent bool
	// waiting limits how many requests wait for the API at the same time.
	waiting chan struct{}
	errOut  io.Writer

	pending sync.WaitGroup

	mu       sync.Mutex // guards the fields below
	out      io.Writer
	buf      []byte
	writeErr error
}

// newHelper returns a helper without a directory, which must be set before use.
// concurrency is the number of channels Squid uses, or 0 for none.
func newHelper(concurrency int, out, errOut io.Writer) *helper {
	return &helper{
		concurrent: concurrency > 0,
		waiting:    make(chan struct{}, concurrency),
		out:        out,
		errOut:     errOut,
	}
}

// serve answers every line read from in with exactly one line on out, which is
// what keeps Squid's requests and our replies in step.
func (h *helper) serve(in io.Reader) error {
	scanner := bufio.NewScanner(in)
	for scanner.Scan() {
		h.handle(scanner.Bytes())
	}
	h.pending.Wait()
	if err := scanner.Err(); err != nil {
		return fmt.Errorf("error reading request: %w", err)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.writeErr
}

// handle answers one request. It modifies line and does not keep it. Answering
// from memory does not allocate.
func (h *helper) handle(line []byte) {
	var channel []byte
	malformed := errMalformed
	if h.concurrent {
		malformed = errMalformedChannel
		channel, line = nextField(line)
		if !isNumber(channel) {
			h.reply(nil, false, malformed)
			return
		}
	}
	group, line := nextField(line)
	ip, line := nextField(line)
	if rest, _ := nextField(line); len(ip) == 0 || len(rest) != 0 {
		if !h.concurrent && len(rest) != 0 && isNumber(group) {
			// Squid was probably configured with concurrency= and we were not.
			// It aborts if a reply does not start with the channel ID.
			channel = group
		}
		h.reply(channel, false, malformed)
		return
	}
	group, ok := unescape(group)
	if !ok {
		h.reply(channel, false, errEscape)
		return
	}

	member, done, err := h.dir.Lookup(group, ip)
	switch {
	case done:
		h.reply(channel, member, err)
	case h.concurrent:
		// Do not hold up the other channels.
		h.waitAsync(bytes.Clone(channel), bytes.Clone(group), bytes.Clone(ip))
	default:
		member, err = h.dir.Wait(group, ip)
		h.reply(channel, member, err)
	}
}

func (h *helper) waitAsync(channel, group, ip []byte) {
	// Squid has at most one request per channel, so this only blocks if it was
	// configured with more channels than we were.
	h.waiting <- struct{}{}
	h.pending.Go(func() {
		defer func() { <-h.waiting }()
		member, err := h.dir.Wait(group, ip)
		h.reply(channel, member, err)
	})
}

func (h *helper) reply(channel []byte, member bool, err error) {
	result := resultNoMatch
	switch {
	case err != nil:
		h.logf("error checking group: %v", err)
		result = resultBroken
	case member:
		result = resultMatch
	}

	h.mu.Lock()
	defer h.mu.Unlock()
	h.buf = h.buf[:0]
	if len(channel) > 0 {
		h.buf = append(h.buf, channel...)
		h.buf = append(h.buf, ' ')
	}
	h.buf = append(h.buf, result...)
	h.buf = append(h.buf, '\n')
	if _, err := h.out.Write(h.buf); err != nil && h.writeErr == nil {
		h.writeErr = fmt.Errorf("error writing reply: %w", err)
	}
}

func (h *helper) logf(format string, args ...any) {
	// One write per message, so that concurrent messages do not mix.
	io.WriteString(h.errOut, "squidgate: "+fmt.Sprintf(format, args...)+"\n")
}

// nextField returns the first space separated field of b and what follows it.
func nextField(b []byte) (field, rest []byte) {
	b = bytes.TrimLeft(b, " \t\r")
	if i := bytes.IndexAny(b, " \t\r"); i >= 0 {
		return b[:i], b[i:]
	}
	return b, nil
}

func isNumber(b []byte) bool {
	for _, c := range b {
		if c < '0' || c > '9' {
			return false
		}
	}
	return len(b) > 0
}

// unescape decodes %XX in place. Squid URL-escapes each value, so "My Group"
// arrives as "My%20Group".
func unescape(b []byte) ([]byte, bool) {
	r := bytes.IndexByte(b, '%')
	if r < 0 {
		return b, true
	}
	w := r
	for r < len(b) {
		c := b[r]
		if c == '%' {
			if r+2 >= len(b) {
				return nil, false
			}
			hi, lo := unhex(b[r+1]), unhex(b[r+2])
			if hi > 0xf || lo > 0xf {
				return nil, false
			}
			c = hi<<4 | lo
			r += 2
		}
		b[w] = c
		w++
		r++
	}
	return b[:w], true
}

// unhex returns the value of a hexadecimal digit, or 0xff.
func unhex(c byte) byte {
	switch {
	case '0' <= c && c <= '9':
		return c - '0'
	case 'a' <= c && c <= 'f':
		return c - 'a' + 10
	case 'A' <= c && c <= 'F':
		return c - 'A' + 10
	}
	return 0xff
}
