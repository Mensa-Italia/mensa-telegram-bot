package utils

import (
	"regexp"
	"strings"
)

var mensaEmailRe = regexp.MustCompile(`^[a-z]+\.[a-z]+(\.?[0-9]{1,2})?@mensa\.it$`)

// IsValidMensaEmail validates email format for Mensa Italy
// Accepts nome.cognome@mensa.it, optionally followed by one or two digits,
// with or without a dot before them: nome.cognome12@mensa.it, nome.cognome.1@mensa.it
func IsValidMensaEmail(email string) bool {
	return mensaEmailRe.MatchString(strings.ToLower(strings.TrimSpace(email)))
}
