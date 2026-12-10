package inbox

import (
	"context"
	"time"
)

// BotLink says that a bot in Orca has a task: handed over from the panel, or
// taken by the bot itself when the user gave it the task in a chat.
type BotLink struct {
	TaskID int64  `json:"task_id"`
	Bot    string `json:"bot"`
	By     string `json:"by"` // "panel" or "bot"
	At     string `json:"at"`
}

// SaveBotLink records the link; a later one replaces the earlier.
func (s *Store) SaveBotLink(ctx context.Context, taskID int64, bot, by string) (BotLink, error) {
	l := BotLink{TaskID: taskID, Bot: bot, By: by, At: time.Now().UTC().Format(time.RFC3339)}
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO bot_links (task_id, bot, by, at) VALUES (?,?,?,?)
		 ON CONFLICT(task_id) DO UPDATE SET bot=excluded.bot, by=excluded.by, at=excluded.at`,
		l.TaskID, l.Bot, l.By, l.At)
	return l, err
}

// BotLinks returns the latest links, newest first.
func (s *Store) BotLinks(ctx context.Context) ([]BotLink, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT task_id, bot, by, at FROM bot_links ORDER BY at DESC LIMIT 500`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []BotLink{}
	for rows.Next() {
		var l BotLink
		if err := rows.Scan(&l.TaskID, &l.Bot, &l.By, &l.At); err != nil {
			return nil, err
		}
		out = append(out, l)
	}
	return out, rows.Err()
}
