package agent

import (
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/mevarx/Perrin/internal/session"
)

func handleFork(c CommandContext, arg string) CommandResult {
	if c.Session == nil || c.Session.Store() == nil || c.Session.ID() == "" {
		return CommandResult{Handled: true, Error: errors.New("forking requires a saved session")}
	}
	args := strings.Fields(arg)
	list := len(args) > 0 && args[0] == "points"
	if list {
		args = args[1:]
	}
	var messageID int64
	if len(args) > 1 {
		return CommandResult{Handled: true, Error: errors.New("usage: /fork [message_id | points [before_id]]")}
	}
	if len(args) == 1 {
		var err error
		messageID, err = strconv.ParseInt(args[0], 10, 64)
		if err != nil || messageID <= 0 {
			return CommandResult{Handled: true, Error: fmt.Errorf("invalid message ID %q", args[0])}
		}
	}
	c.Session.FlushMessages()
	store, id := c.Session.Store(), c.Session.ID()
	if list {
		return listForkPoints(c, store, id, messageID)
	}
	fork, err := store.ForkSession(c.Context(), id, messageID)
	if err != nil {
		return CommandResult{Handled: true, Error: fmt.Errorf("could not fork session: %w", err)}
	}
	data, _ := json.Marshal(fork)
	return CommandResult{
		Handled: true, Tool: "session_fork", Data: data,
		Output: fmt.Sprintf("Created fork %s from message %d in %s. Open it with /resume %s.",
			fork.SessionID, fork.ParentMessageID, fork.ParentSessionID, fork.SessionID),
	}
}

func listForkPoints(c CommandContext, store *session.SessionStore, id string, before int64) CommandResult {
	const pageSize = 20
	points, err := store.ListForkPoints(c.Context(), id, before, pageSize+1)
	if err != nil {
		return CommandResult{Handled: true, Error: fmt.Errorf("could not list fork points: %w", err)}
	}
	var nextBefore int64
	if len(points) > pageSize {
		points = points[:pageSize]
		nextBefore = points[len(points)-1].MessageID
	}
	var text strings.Builder
	if len(points) == 0 {
		text.WriteString("No saved assistant replies in this page.")
	} else {
		text.WriteString("Run /fork MESSAGE_ID to create a fork at a saved reply.\n")
		for _, p := range points {
			fmt.Fprintf(&text, "\n%d  %s  %s", p.MessageID, p.CreatedAt.Local().Format("Jan 02 15:04"), p.Excerpt)
		}
		if nextBefore > 0 {
			fmt.Fprintf(&text, "\n\nOlder replies are available with /fork points %d.", nextBefore)
		}
	}
	data, _ := json.Marshal(struct {
		SessionID  string              `json:"session_id"`
		Points     []session.ForkPoint `json:"points"`
		NextBefore int64               `json:"next_before,omitempty"`
	}{SessionID: id, Points: points, NextBefore: nextBefore})
	return CommandResult{Handled: true, Tool: "session_fork_points", Output: text.String(), Data: data}
}
