package config

import "testing"

func TestLoadRequiresTheEssentials(t *testing.T) {
	base := map[string]string{
		"PUBLIC_URL": "https://x/admin/", "BOT_TOKEN": "t", "ADMIN_TELEGRAM_IDS": "1, 2",
		"DATABASE_URL": "postgres://x", "DEV_LOG_LINKS": "",
	}
	set := func(over map[string]string) {
		for k, v := range base {
			t.Setenv(k, v)
		}
		for k, v := range over {
			t.Setenv(k, v)
		}
	}
	set(nil)
	c, err := Load()
	if err != nil || c.PublicURL != "https://x/admin" || !c.Admins[1] || !c.Admins[2] || len(c.Admins) != 2 {
		t.Fatalf("%+v %v", c, err)
	}
	for _, bad := range []map[string]string{
		{"PUBLIC_URL": ""}, {"BOT_TOKEN": ""}, {"ADMIN_TELEGRAM_IDS": ""}, {"ADMIN_TELEGRAM_IDS": "1,x"},
	} {
		set(bad)
		if _, err := Load(); err == nil {
			t.Errorf("%v: want an error", bad)
		}
	}
	set(map[string]string{"BOT_TOKEN": "", "DEV_LOG_LINKS": "true"})
	if _, err := Load(); err != nil {
		t.Fatalf("dev mode without a token: %v", err)
	}
}
