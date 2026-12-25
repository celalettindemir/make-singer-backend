package social

import "time"

// MusicalKey is contract §4.1: { tonic, mod }.
type MusicalKey struct {
	Tonic string `json:"tonic"`
	Mode  string `json:"mode"`
}

// StructureItem is one section of the song structure.
type StructureItem struct {
	ID   string  `json:"id"`
	Type string  `json:"type"`
	Bars float64 `json:"bars"`
}

// LyricsSection and Lyrics are contract §4.1 Sozler.
type LyricsSection struct {
	SectionID string   `json:"sectionId"`
	Type      string   `json:"type"`
	Lines     []string `json:"lines"`
}

type Lyrics struct {
	Sections []LyricsSection `json:"sections"`
}

// SourceSummary is a cover's original. If the original was deleted, Deleted
// is true and the other fields hold the last known values. Genre and WorldID
// say which picture the original has; they are absent when the original is
// hidden from the viewer or has no world.
type SourceSummary struct {
	PublicationID string `json:"publicationId"`
	Title         string `json:"title"`
	OwnerUsername string `json:"ownerUsername"`
	Deleted       bool   `json:"deleted"`
	Genre         string `json:"genre,omitempty"`
	WorldID       string `json:"worldId,omitempty"`
}

// PublicationSummary is contract §4.1. Source is VISIBLE as null on a
// publication that is not a cover (no omitempty); Waveform is never null.
type PublicationSummary struct {
	ID             string         `json:"id"`
	Slug           string         `json:"slug"`
	Title          string         `json:"title"`
	Owner          ProfileSummary `json:"owner"`
	Genre          string         `json:"genre"`
	BPM            int            `json:"bpm"`
	MusicalKey     MusicalKey     `json:"key"`
	DurationSec    int            `json:"durationSec"`
	Waveform       []float64      `json:"waveform"`
	LikeCount      int            `json:"likeCount"`
	CommentCount   int            `json:"commentCount"`
	CoverCount     int            `json:"coverCount"`
	LikedByMe      bool           `json:"likedByMe"`
	BackingEnabled bool           `json:"backingEnabled"`
	Source         *SourceSummary `json:"source"`
	CreatedAt      time.Time      `json:"createdAt"`
	// Removed is set only in the owner's own list when moderation removed it.
	Removed bool `json:"removed,omitempty"`
	// WorldID is the felt world the publication shows, as the app sent it.
	WorldID string `json:"worldId,omitempty"`
}

// PublicationDetail is contract §4.1. Visibility is always sent.
type PublicationDetail struct {
	PublicationSummary
	Description     string          `json:"description"`
	CommentsEnabled bool            `json:"commentsEnabled"`
	Lyrics          Lyrics          `json:"lyrics"`
	Structure       []StructureItem `json:"structure"`
	Status          string          `json:"status"`
	IsMine          bool            `json:"isMine"`
	Visibility      string          `json:"visibility"`
}

// StemInput is one stem in a publication request. URL is the render
// result's fileUrl (a full address or a bare key).
type StemInput struct {
	ID         string  `json:"id"`
	Instrument string  `json:"instrument"`
	URL        string  `json:"url"`
	Duration   float64 `json:"duration"`
}

// PublicationRequest is the POST /publications body (mobile PublishInput).
type PublicationRequest struct {
	Title               string          `json:"title"`
	Description         string          `json:"description"`
	Visibility          string          `json:"visibility"`
	BackingEnabled      bool            `json:"backingEnabled"`
	CommentsEnabled     bool            `json:"commentsEnabled"`
	MasterURL           string          `json:"masterUrl"`
	Stems               []StemInput     `json:"stems"`
	Lyrics              Lyrics          `json:"lyrics"`
	Structure           []StructureItem `json:"structure"`
	Genre               string          `json:"genre"`
	BPM                 int             `json:"bpm"`
	MusicalKey          MusicalKey      `json:"key"`
	DurationSec         int             `json:"durationSec"`
	SourcePublicationID *string         `json:"sourcePublicationId"`
	WorldID             *string         `json:"worldId"`
}

// PublicationResponse is the POST /publications 202 body.
type PublicationResponse struct {
	ID     string `json:"id"`
	Slug   string `json:"slug"`
	Status string `json:"status"`
}

// PublicationPatch is PATCH /publications/{id}; only the fields that are sent change.
type PublicationPatch struct {
	Description     *string `json:"description"`
	BackingEnabled  *bool   `json:"backingEnabled"`
	Visibility      *string `json:"visibility"`
	CommentsEnabled *bool   `json:"commentsEnabled"`
}

// FileLink and PublicationFiles are the POST /publications/{id}/files response.
type FileLink struct {
	URL       string     `json:"url"`
	ExpiresAt *time.Time `json:"expiresAt,omitempty"`
}

type PublicationFiles struct {
	Master FileLink `json:"master"`
}

// PreparationStem and Preparation are the publications.preparation column: the source
// keys to copy. They stay on the row so that retry can run again with the
// same input; they are never returned to clients.
type PreparationStem struct {
	ID         string  `json:"id"`
	Instrument string  `json:"instrument"`
	Duration   float64 `json:"duration"`
	Key        string  `json:"key"`
}

type Preparation struct {
	MasterKey string            `json:"masterKey"`
	Stems     []PreparationStem `json:"stems"`
}

// StemRecord is an item of publications.stem_list: a copied stem. Key is the
// social/{pubId}/stems/{stemId}.{ext} copy.
type StemRecord struct {
	ID         string  `json:"id"`
	Instrument string  `json:"instrument"`
	Duration   float64 `json:"duration"`
	Key        string  `json:"objectKey"`
}

// PublicationInsert is a validated publication to be written to the store.
type PublicationInsert struct {
	ID                  string
	Slug                string
	OwnerID             string
	Title               string
	Description         string
	Genre               string
	BPM                 int
	MusicalKey          MusicalKey
	DurationSec         int
	Visibility          string
	BackingEnabled      bool
	CommentsEnabled     bool
	Lyrics              Lyrics
	Structure           []StructureItem
	Preparation         Preparation
	SourcePublicationID string // "" means original
	SourceTitle         string
	SourceOwnerUsername string
	WorldID             string // "" means none
}

// PublicationRecord is the detail read from the store plus the internal
// fields the service needs for decisions. Deleted publications are returned
// too (Deleted true); the service applies visibility with CanSeeDetail.
type PublicationRecord struct {
	PublicationDetail
	OwnerID             string
	SourcePublicationID string
	HasStems            bool // the preparation has stems: backing can be enabled later
	MasterKey           string
	Deleted             bool
	ViewerFollows       bool // the viewer follows the owner
	Removed             bool // removed by moderation
	Blocked             bool // a block exists in either direction
	OwnerSuspended      bool // the owner is suspended from Discover
}

// visibilityInput turns the record into a visibility input for the viewer.
func (r *PublicationRecord) visibilityInput(viewerID string) VisibilityInput {
	return VisibilityInput{
		OwnerID: r.OwnerID, ViewerID: viewerID, Visibility: r.Visibility,
		Status: r.Status, Deleted: r.Deleted, ViewerFollows: r.ViewerFollows,
		Blocked: r.Blocked, OwnerSuspended: r.OwnerSuspended, Removed: r.Removed,
	}
}

// PreparationRecord is the row that the social:prepare task reads.
type PreparationRecord struct {
	ID          string
	OwnerID     string
	Status      string
	Deleted     bool
	Preparation Preparation
}

// PreparationResult is what the task writes to the row when it finishes successfully.
type PreparationResult struct {
	MasterKey  string
	Stems      []StemRecord
	Waveform   []float64
	PreviewKey string // "" means no preview
}
