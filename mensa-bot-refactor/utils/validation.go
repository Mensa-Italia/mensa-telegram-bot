package utils

import (
	"regexp"
	"strings"
)

var mensaEmailRe = regexp.MustCompile(`^[a-z]+\.[a-z]+[0-9]{0,2}@mensa\.it$`)

// IsValidMensaEmail validates email format for Mensa Italy
// Accepts nome.cognome@mensa.it, optionally with up to two digits: nome.cognome12@mensa.it
func IsValidMensaEmail(email string) bool {
	return mensaEmailRe.MatchString(strings.ToLower(strings.TrimSpace(email)))
}
