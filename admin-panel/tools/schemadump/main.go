// Command schemadump creates the bot's schema in an empty database by running the bot's own
// database.Init (GORM AutoMigrate). scripts/dump-bot-schema.sh then pg_dumps it into
// testdata/bot_schema.sql, which the panel's tests load: they run against the bot's REAL
// schema, not a hand-written copy that could drift.
//
// This is a separate module so the panel itself never depends on the bot's code.
package main

import (
	"fmt"
	"os"

	"github.com/Mensa-Italia/mensa-telegram-bot/database"
)

func main() {
	if err := database.Init(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
