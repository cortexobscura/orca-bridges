package gate

import (
	"regexp"
	"strings"
)

var (
	// Only plain letters. Another letter can become a plain one in lower case,
	// such as the sign for Kelvin, and then two addresses would look the same.
	email = regexp.MustCompile(`^[a-z0-9.!#$%&'*+/=?^_{|}~-]+@[a-z0-9.-]+$`)
	phone = regexp.MustCompile(`^\+[1-9][0-9]{6,14}$`)
)

// Address returns the one form of an address, or "" for what is not exactly one
// email address or one phone number with its country. Messages writes some
// addresses with E: or P: in front.
func Address(raw string) string {
	for i := range len(raw) {
		if raw[i] > 127 {
			return ""
		}
	}
	s := strings.ToLower(raw)
	for _, front := range []string{"e:", "p:", "mailto:", "tel:"} {
		if rest, ok := strings.CutPrefix(s, front); ok {
			s = rest
			break
		}
	}
	if email.MatchString(s) || phone.MatchString(s) {
		return s
	}
	return ""
}
