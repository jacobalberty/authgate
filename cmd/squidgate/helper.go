package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"net/url"
	"strings"
)

// Replies of the Squid external ACL helper protocol.
const (
	replyMatch   = "OK\n"
	replyNoMatch = "ERR\n"
	// replyBroken means the request could not be evaluated. Squid does not
	// cache it and stops evaluating the access rules without allowing the
	// request. ERR would instead skip the rule, which makes deny rules fail
	// open.
	replyBroken = "BH\n"
)

var errMalformed = errors.New(`malformed request, expected "<group> <ip>"`)

type groupChecker interface {
	IsPeerInGroup(ctx context.Context, group string, ip netip.Addr) (bool, error)
}

// serve answers every line read from in with exactly one line on out, which is
// what keeps Squid's requests and our replies in step.
func serve(ctx context.Context, in io.Reader, out, errOut io.Writer, checker groupChecker) error {
	scanner := bufio.NewScanner(in)
	for scanner.Scan() {
		ok, err := check(ctx, scanner.Text(), checker)

		reply := replyNoMatch
		switch {
		case err != nil:
			fmt.Fprintln(errOut, "squidgate: error checking group:", err)
			reply = replyBroken
		case ok:
			reply = replyMatch
		}
		if _, err := io.WriteString(out, reply); err != nil {
			return fmt.Errorf("error writing reply: %w", err)
		}
	}
	if err := scanner.Err(); err != nil {
		return fmt.Errorf("error reading request: %w", err)
	}
	return nil
}

func check(ctx context.Context, line string, checker groupChecker) (bool, error) {
	fields := strings.Fields(line)
	if len(fields) != 2 {
		return false, errMalformed
	}

	// Squid URL-escapes each value, so "My Group" arrives as "My%20Group".
	group, err := url.PathUnescape(fields[0])
	if err != nil {
		return false, err
	}
	ip, err := netip.ParseAddr(fields[1])
	if err != nil {
		return false, err
	}
	return checker.IsPeerInGroup(ctx, group, ip)
}
