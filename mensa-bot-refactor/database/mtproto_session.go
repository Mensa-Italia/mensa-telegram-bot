package database

import (
	"context"
	"errors"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// MTProtoSession is the bot's MTProto session: the auth key Telegram issued when the bot
// logged in over MTProto, plus the datacenter it lives on.
//
// It exists to make the login happen ONCE. Without it every enumeration generated a fresh
// auth key and called auth.importBotAuthorization again, and Telegram rate-limits exactly
// that: on 2026-12-10, after a day of promotions and /enumerate runs, every login answered
// FLOOD_WAIT for ~33 minutes.
//
// Keyed by the bot's numeric id (the part of BOT_TOKEN before the colon), so a token for a
// different bot never reuses another bot's session. Treat the row like the token: it lets
// whoever holds it act as the bot over MTProto.
type MTProtoSession struct {
	BotID     int64  `gorm:"primaryKey;autoIncrement:false"`
	Data      []byte `gorm:"not null"`
	UpdatedAt time.Time
}

func (MTProtoSession) TableName() string { return "mtproto_sessions" }

// MTProtoSessionStorage implements gotd's session.Storage on Postgres.
type MTProtoSessionStorage struct {
	BotID int64
}

// LoadSession returns the stored session, or nil when there is none: gotd reads an empty
// session as "not found" and logs in from scratch.
func (s MTProtoSessionStorage) LoadSession(ctx context.Context) ([]byte, error) {
	var row MTProtoSession
	err := Get().WithContext(ctx).First(&row, "bot_id = ?", s.BotID).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return row.Data, nil
}

// StoreSession saves the session, replacing the previous one.
func (s MTProtoSessionStorage) StoreSession(ctx context.Context, data []byte) error {
	return Get().WithContext(ctx).Clauses(clause.OnConflict{
		Columns:   []clause.Column{{Name: "bot_id"}},
		DoUpdates: clause.AssignmentColumns([]string{"data", "updated_at"}),
	}).Create(&MTProtoSession{BotID: s.BotID, Data: data}).Error
}
