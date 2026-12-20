package session

import (
	"context"
	"time"
)

// fileExpiryEvery is how often the files past their age are looked for.
const fileExpiryEvery = 6 * time.Hour

// RunFileExpiry removes, a few minutes after start and then every few
// hours, the data of files older than maxAge (the hub's
// ATTACHMENT_MAX_AGE): what the owner and the agents attached to
// conversations and chats. Only the leader does it.
func (s *Service) RunFileExpiry(ctx context.Context, maxAge time.Duration) {
	t := time.NewTimer(2 * time.Minute)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		if s.Leading == nil || s.Leading() {
			s.ExpireFiles(ctx, maxAge)
		}
		t.Reset(fileExpiryEvery)
	}
}

// ExpireFiles removes the data of the conversation files and chat
// attachments older than maxAge. Their messages keep the text and show the
// files' names as expired. Exported for tests.
func (s *Service) ExpireFiles(ctx context.Context, maxAge time.Duration) {
	if maxAge <= 0 {
		return
	}
	before := time.Now().Add(-maxAge)
	// The first run after the setting is turned on can rewrite gigabytes.
	ctx, cancel := context.WithTimeout(ctx, 30*time.Minute)
	defer cancel()
	files, fileBytes, err := s.Store.Conversations().ExpireFiles(ctx, before)
	if err != nil {
		s.Log.Warn("expiring conversation files failed", "err", err)
	}
	atts, attBytes, err := s.Store.Chats().ExpireAttachments(ctx, before)
	if err != nil {
		s.Log.Warn("expiring chat attachments failed", "err", err)
	}
	if files+atts > 0 {
		s.Log.Info("removed the data of old files", "older_than", maxAge.String(),
			"conversation_files", files, "chat_attachments", atts, "bytes", fileBytes+attBytes)
	}
}
