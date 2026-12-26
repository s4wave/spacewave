package tptaddr

import "strings"

// TptAddrDelimiter is the delimiter for tpt addr sections.
const TptAddrDelimiter = '|'

// ParseTptAddr parses a transport address string.
func ParseTptAddr(tptAddr string) (transportID, addr string, err error) {
	idx := strings.IndexByte(tptAddr, TptAddrDelimiter)
	if idx <= 0 || idx >= len(tptAddr)-1 {
		return "", "", ErrInvalidTptAddr
	}
	return tptAddr[:idx], tptAddr[idx+1:], nil
}
