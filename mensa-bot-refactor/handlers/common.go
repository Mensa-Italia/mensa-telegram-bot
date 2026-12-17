package handlers

import "github.com/go-telegram/bot/models"

// IsPrivateChat checks if the update comes from a private chat
func IsPrivateChat(update *models.Update) bool {
	if update.Message != nil {
		return update.Message.Chat.Type == "private"
	}
	if update.CallbackQuery != nil && update.CallbackQuery.Message.Message != nil {
		return update.CallbackQuery.Message.Message.Chat.Type == "private"
	}
	return false
}

// isGatedChat reports whether the bot manages membership of a chat of this type: groups,
// supergroups and channels. Channels behave like supergroups for everything the bot does
// (join requests, chat_member updates, banChatMember, getChatMember, MTProto enumeration);
// the one difference is that a message sent to a channel is a post every subscriber sees,
// so nothing may be sent there (see MyChatMemberHandler).
func isGatedChat(t models.ChatType) bool {
	return t == models.ChatTypeGroup || t == models.ChatTypeSupergroup || t == models.ChatTypeChannel
}
