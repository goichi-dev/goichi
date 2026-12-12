// Package logtext keeps what a client sent from writing log lines of its own.
package logtext

import (
	"fmt"
	"strconv"
	"unicode/utf8"
)

// Safe returns b with control characters escaped, so it stays on one line and
// cannot drive a terminal.
func Safe[T string | []byte](b T) string {
	s := string(b)
	for i := 0; i < len(s); {
		r, size := utf8.DecodeRuneInString(s[i:])
		if r < 0x20 || r == 0x7f || (r >= 0x80 && r < 0xa0) || r == 0x2028 || r == 0x2029 ||
			(r == utf8.RuneError && size == 1) {
			q := strconv.Quote(s)
			return q[1 : len(q)-1]
		}
		i += size
	}
	return s
}

// Value is Safe for an error or a recovered panic, whose text often repeats
// what the client sent.
func Value(v any) string { return Safe(fmt.Sprint(v)) }
