package social

import "time"

// ProfileSummary is contract §4.1. avatarColor is not stored; it is derived
// from the user ID (AvatarColor).
type ProfileSummary struct {
	Username    string `json:"username"`
	DisplayName string `json:"displayName"`
	AvatarColor int    `json:"avatarColor"`
}

// Stats are the counters on a profile. songs/covers count only publications
// that the viewer can see, that are published and not deleted.
type Stats struct {
	Songs     int `json:"songs"`
	Followers int `json:"followers"`
	Following int `json:"following"`
	Covers    int `json:"cover"`
}

// Profile is contract §4.1.
type Profile struct {
	ProfileSummary
	Bio          string `json:"bio"`
	Stats        Stats  `json:"stats"`
	FollowedByMe bool   `json:"isFollowing"`
	IsMe         bool   `json:"isMe"`
}

// ProfileInput is the PUT /profile/me body.
type ProfileInput struct {
	Username    string `json:"username"`
	DisplayName string `json:"displayName"`
	Bio         string `json:"bio"`
}

// UsernameAvailability is the GET /profile/username-availability response.
// Suggestion is set when the name is taken and a free numeric suffix was
// found; otherwise it is null.
type UsernameAvailability struct {
	Available  bool    `json:"available"`
	Suggestion *string `json:"suggestion"`
}

// ProfileRecord is a social.profiles row.
type ProfileRecord struct {
	UserID      string
	Username    string
	DisplayName string
	Bio         string
	CreatedAt   time.Time
}

// ProfileCounts are a profile's counters as seen by the viewer.
type ProfileCounts struct {
	Stats        Stats
	FollowedByMe bool
}
