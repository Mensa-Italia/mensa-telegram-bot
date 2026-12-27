package members

import "testing"

func TestNormalise(t *testing.T) {
	ok := Member{TelegramID: 1, MemberNumber: 2, FirstName: " Ada ", LastName: "L", Email: " Ada.L@Mensa.IT ", Language: "it"}
	m := ok
	if err := m.Normalise(); err != nil || m.Email != "ada.l@mensa.it" || m.FirstName != "Ada" {
		t.Fatalf("%+v %v", m, err)
	}
	for name, change := range map[string]func(*Member){
		"no id":                   func(m *Member) { m.TelegramID = 0 },
		"no number":               func(m *Member) { m.MemberNumber = 0 },
		"no name":                 func(m *Member) { m.FirstName = "  " },
		"italian without mensa":   func(m *Member) { m.Email = "a@example.org" },
		"international, no email": func(m *Member) { m.International, m.Email = true, "nope" },
		"language":                func(m *Member) { m.Language = "fr" },
	} {
		m := ok
		change(&m)
		if m.Normalise() == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}
