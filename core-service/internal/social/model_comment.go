package social

import "time"

// Comment is contract §4.1. TimeMs is VISIBLE as null on an untimed comment.
type Comment struct {
	ID        string         `json:"id"`
	Author    ProfileSummary `json:"author"`
	Text      string         `json:"text"`
	TimeMs    *int           `json:"timeMs"`
	CreatedAt time.Time      `json:"createdAt"`
	CanDelete bool           `json:"canDelete"`
	Removed   bool           `json:"removed,omitempty"`
}

// CommentInput is the POST /publications/{id}/comments body.
type CommentInput struct {
	Text   string `json:"text"`
	TimeMs *int   `json:"timeMs"`
}

// CommentInsert is a validated comment to be written to the store.
type CommentInsert struct {
	ID            string
	PublicationID string
	AuthorID      string
	Text          string
	TimeMs        *int
}

// CommentRecord is the row that the delete decision needs.
type CommentRecord struct {
	ID                 string
	PublicationID      string
	AuthorID           string
	PublicationOwnerID string
	Deleted            bool
	// Removed is a moderation removal; AuthorBlocked is a block in either
	// direction between the viewer and the author; AuthorSuspended is the
	// author's Discover suspension (the viewer's own comments are exempt).
	Removed         bool
	AuthorBlocked   bool
	AuthorSuspended bool
}
