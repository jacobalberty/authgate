package main

import (
	"bytes"
	"encoding/hex"
	"errors"

	"github.com/jacobalberty/authgate/internal/membership"
)

// This file has the text format of the Squid external ACL helper protocol:
//
//	request: [channel] group ip
//	reply:   [channel] result
//
// The channel is only present if concurrency= is set in external_acl_type.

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

// request is one line from Squid. It refers to the memory of that line.
type request struct {
	channel []byte // empty if there is none
	query   membership.Query
}

func (r request) clone() request {
	return request{
		channel: bytes.Clone(r.channel),
		query: membership.Query{
			Group: bytes.Clone(r.query.Group),
			IP:    bytes.Clone(r.query.IP),
		},
	}
}

// parseRequest parses a line, which it modifies. If it fails, the returned
// request still has the channel that the reply must be sent to.
func parseRequest(line []byte, concurrent bool) (request, error) {
	var req request
	malformed := errMalformed
	if concurrent {
		malformed = errMalformedChannel
		req.channel, line = nextField(line)
		if !isNumber(req.channel) {
			return request{}, malformed
		}
	}

	group, line := nextField(line)
	ip, line := nextField(line)
	extra, _ := nextField(line)
	if len(extra) > 0 && !concurrent && isNumber(group) {
		// Squid was probably configured with concurrency= and we were not. It
		// aborts if a reply does not start with the channel.
		req.channel = group
	}
	if len(ip) == 0 || len(extra) > 0 {
		return req, malformed
	}

	group, ok := unescape(group)
	if !ok {
		return req, errEscape
	}
	req.query = membership.Query{Group: group, IP: ip}
	return req, nil
}

// appendReply appends the reply line for a channel, which may be empty, to buf.
func appendReply(buf, channel []byte, answer membership.Answer) []byte {
	if len(channel) > 0 {
		buf = append(buf, channel...)
		buf = append(buf, ' ')
	}
	buf = append(buf, result(answer)...)
	return append(buf, '\n')
}

func result(answer membership.Answer) string {
	switch answer {
	case membership.Member:
		return resultMatch
	case membership.NotMember:
		return resultNoMatch
	default:
		return resultBroken
	}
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

// unescape decodes %XX in place, so that it does not allocate. Squid URL-escapes
// each value, so "My Group" arrives as "My%20Group".
func unescape(b []byte) (decoded []byte, ok bool) {
	decoded = b[:0]
	for {
		text, rest, found := bytes.Cut(b, []byte{'%'})
		decoded = append(decoded, text...)
		if !found {
			return decoded, true
		}
		if len(rest) < 2 {
			return nil, false
		}
		end := len(decoded)
		decoded = append(decoded, 0)
		if _, err := hex.Decode(decoded[end:], rest[:2]); err != nil {
			return nil, false
		}
		b = rest[2:]
	}
}
