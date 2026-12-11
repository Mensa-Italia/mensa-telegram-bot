package utils

import "testing"

func TestIsValidMensaEmail(t *testing.T) {
	cases := map[string]bool{
		"mario.rossi@mensa.it":      true,
		"  Mario.Rossi@MENSA.IT ":   true,
		"mario.rossi1@mensa.it":     true,
		"mario.rossi12@mensa.it":    true,
		"mario.rossi123@mensa.it":   false,
		"mario.rossi.1@mensa.it":    true,
		"mario.rossi.12@mensa.it":   true,
		"mario.rossi.123@mensa.it":  false,
		"mario.rossi.@mensa.it":     false,
		"mario.rossi.a@mensa.it":    false,
		"mario.rossi.1.2@mensa.it":  false,
		"mario.rossi1.2@mensa.it":   false,
		"mariorossi@mensa.it":       false,
		"mario.rossi@gmail.com":     false,
		"mario.rossi@mensa.it.evil": false,
		"mario.rossi@notmensa.it":   false,
		"mario.de.rossi@mensa.it":   false,
		"":                          false,
	}
	for email, want := range cases {
		if got := IsValidMensaEmail(email); got != want {
			t.Errorf("IsValidMensaEmail(%q) = %v, want %v", email, got, want)
		}
	}
}
