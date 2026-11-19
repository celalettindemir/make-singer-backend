package social

import "time"

// ReportGroup is the reports on one target (admin contract ReportGroup).
// ClosedAt and Result are set only on a closed group.
type ReportGroup struct {
	TargetType    string         `json:"targetType"`
	TargetID      string         `json:"targetId"`
	Preview       string         `json:"preview"`
	OwnerUserID   string         `json:"ownerUserId"`
	OwnerUsername *string        `json:"ownerUsername"`
	Reasons       map[string]int `json:"reasons"`
	Count         int            `json:"count"`
	FirstAt       time.Time      `json:"firstAt"`
	LastAt        time.Time      `json:"lastAt"`
	TargetDeleted bool           `json:"targetDeleted"`
	ClosedAt      *time.Time     `json:"closedAt,omitempty"`
	Result        string         `json:"result,omitempty"`
}

// ReportEntry is one report of a group, oldest first in the detail.
type ReportEntry struct {
	ReporterUserID   string    `json:"reporterUserId"`
	ReporterUsername *string   `json:"reporterUsername"`
	Reason           string    `json:"reason"`
	Note             string    `json:"note"`
	CreatedAt        time.Time `json:"createdAt"`
}

// ModerationOwner is the target owner's history.
type ModerationOwner struct {
	UserID          string  `json:"userId"`
	Username        *string `json:"username"`
	Suspended       bool    `json:"suspended"`
	ReportsReceived int     `json:"reportsReceived"`
	Removals        int     `json:"removals"`
}

// ReportedPublication is the publication content of a report detail.
// AudioURL is filled by the caller (signed link); AudioKey never leaves.
type ReportedPublication struct {
	Title       string  `json:"title"`
	Description string  `json:"description"`
	Lyrics      string  `json:"lyrics"`
	Visibility  string  `json:"visibility"`
	Status      string  `json:"status"`
	Removed     bool    `json:"removed"`
	Deleted     bool    `json:"deleted"`
	AudioURL    *string `json:"audioUrl"`
	AudioKey    *string `json:"-"`
}

// ReportedComment is the comment content of a report detail.
type ReportedComment struct {
	Text             string `json:"text"`
	TimeMs           *int   `json:"timeMs"`
	PublicationTitle string `json:"publicationTitle"`
	Removed          bool   `json:"removed"`
	Deleted          bool   `json:"deleted"`
}

// ReportedProfile is the profile content of a report detail.
type ReportedProfile struct {
	Username    string `json:"username"`
	DisplayName string `json:"displayName"`
	Bio         string `json:"bio"`
}

// ReportDetail is one group with its content, owner and reports. Exactly one
// of Publication, Comment, Profile is set, matching Group.TargetType.
type ReportDetail struct {
	Group       ReportGroup          `json:"group"`
	Publication *ReportedPublication `json:"publication,omitempty"`
	Comment     *ReportedComment     `json:"comment,omitempty"`
	Profile     *ReportedProfile     `json:"profile,omitempty"`
	Owner       ModerationOwner      `json:"owner"`
	Reports     []ReportEntry        `json:"reports"`
}

// ReportGroupPage is GET /reports: a page of groups plus the open-group
// count, which is set for both tabs.
type ReportGroupPage struct {
	Groups     []ReportGroup `json:"groups"`
	OpenCount  int           `json:"openCount"`
	NextCursor *string       `json:"nextCursor"`
}

// Suspension is the suspension of a user (admin contract UserModeration.suspended).
type Suspension struct {
	Since time.Time `json:"since"`
	By    string    `json:"by"`
	Note  string    `json:"note"`
}

// ModerationLogEntry is one moderation record about a user.
type ModerationLogEntry struct {
	Action     string    `json:"action"`
	By         string    `json:"by"`
	Note       string    `json:"note"`
	TargetType *string   `json:"targetType,omitempty"`
	TargetID   *string   `json:"targetId,omitempty"`
	CreatedAt  time.Time `json:"createdAt"`
}

// UserModeration is one user's moderation record (admin contract).
type UserModeration struct {
	Suspended       *Suspension          `json:"suspended"`
	Profile         *ReportedProfile     `json:"profile"`
	ReportsReceived int                  `json:"reportsReceived"`
	Removals        int                  `json:"removals"`
	Log             []ModerationLogEntry `json:"log"`
}
