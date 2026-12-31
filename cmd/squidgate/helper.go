package main

import (
	"bufio"
	"fmt"
	"io"
	"log"
	"sync"

	"github.com/jacobalberty/authgate/internal/membership"
)

// directory is implemented by membership.Directory.
type directory interface {
	Lookup(membership.Query) (membership.Answer, error)
	Wait(membership.Query) (membership.Answer, error)
}

type helper struct {
	dir directory
	// concurrent means that each request starts with a channel, and that
	// replies may be sent in any order.
	concurrent bool
	// waiting limits how many requests wait for the API at the same time.
	waiting chan struct{}
	logger  *log.Logger

	pending sync.WaitGroup

	mu       sync.Mutex // guards the fields below
	out      io.Writer
	buf      []byte
	writeErr error
}

// newHelper returns a helper that writes replies to out. concurrency is the
// number of channels Squid uses, or 0 for none.
func newHelper(dir directory, concurrency int, out io.Writer, logger *log.Logger) *helper {
	return &helper{
		dir:        dir,
		concurrent: concurrency > 0,
		waiting:    make(chan struct{}, concurrency),
		out:        out,
		logger:     logger,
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
	req, err := parseRequest(line, h.concurrent)
	if err != nil {
		h.reply(req.channel, membership.Unknown, err)
		return
	}

	answer, err := h.dir.Lookup(req.query)
	switch {
	case err != nil || answer != membership.Unknown:
		h.reply(req.channel, answer, err)
	case h.concurrent:
		// Do not hold up the other channels.
		h.waitAsync(req.clone())
	default:
		h.wait(req)
	}
}

func (h *helper) wait(req request) {
	answer, err := h.dir.Wait(req.query)
	h.reply(req.channel, answer, err)
}

func (h *helper) waitAsync(req request) {
	// Squid has at most one request per channel, so this only blocks if it was
	// configured with more channels than we were.
	h.waiting <- struct{}{}
	h.pending.Go(func() {
		defer func() { <-h.waiting }()
		h.wait(req)
	})
}

func (h *helper) reply(channel []byte, answer membership.Answer, err error) {
	if err != nil {
		h.logger.Printf("error checking group: %v", err)
		answer = membership.Unknown
	}

	h.mu.Lock()
	defer h.mu.Unlock()
	h.buf = appendReply(h.buf[:0], channel, answer)
	if _, err := h.out.Write(h.buf); err != nil && h.writeErr == nil {
		h.writeErr = fmt.Errorf("error writing reply: %w", err)
	}
}
