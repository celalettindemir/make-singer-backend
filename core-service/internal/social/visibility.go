package social

import "fmt"

// Visibility and status values (contract §3).
const (
	VisibilityPublic    = "public"
	VisibilityFollowers = "followers"
	VisibilityLink      = "link"

	StatusPreparing = "preparing"
	StatusPublished = "published"
	StatusFailed    = "failed"
)

// VisibilityInput is everything needed to decide whether a publication is
// visible to a viewer.
type VisibilityInput struct {
	OwnerID       string
	ViewerID      string
	Visibility    string
	Status        string
	Deleted       bool
	ViewerFollows bool // whether the viewer follows the owner

	Blocked        bool // a block exists between viewer and owner, in either direction
	OwnerSuspended bool // the owner is suspended from Discover
	Removed        bool // removed by moderation
}

// canSee is the single source of truth for the spec §4.9 table:
//   - nobody sees a deleted publication (owner included; repeating DELETE is 404).
//   - nobody sees a publication across a block (either direction).
//   - a moderation-removed publication is hidden in the detail from everyone
//     (owner included); in lists only its owner sees it.
//   - the owner sees their own publication in every status (hazirlaniyor and hata included).
//   - a suspended owner's publications are hidden from everyone else.
//   - others see only "published": everyone always, followers only those who
//     follow, link only in the detail.
//
// visibilityCondition builds the same rule in SQL; their equality is checked
// with all combinations in the live Postgres test.
func canSee(input VisibilityInput, detail bool) bool {
	if input.Deleted {
		return false
	}
	if input.Blocked {
		return false
	}
	isOwner := input.ViewerID != "" && input.OwnerID == input.ViewerID
	if input.Removed && (detail || !isOwner) {
		return false
	}
	if isOwner {
		return true
	}
	if input.OwnerSuspended {
		return false
	}
	if input.Status != StatusPublished {
		return false
	}
	switch input.Visibility {
	case VisibilityPublic:
		return true
	case VisibilityFollowers:
		return input.ViewerFollows
	case VisibilityLink:
		return detail
	}
	return false
}

// CanSeeDetail is the rule for a detail opened by id or slug.
func CanSeeDetail(input VisibilityInput) bool { return canSee(input, true) }

// CanSeeInList is the rule for profile lists and counters; link
// publications are listed only to their owner.
func CanSeeInList(input VisibilityInput) bool { return canSee(input, false) }

// blockExists is the SQL for "a block exists between ownerCol and viewer in
// either direction". Both arguments are constant strings.
func blockExists(ownerCol, viewer string) string {
	return fmt.Sprintf(`EXISTS (SELECT 1 FROM sosyal.engel e WHERE (e.engelleyen_id = %[2]s AND e.engellenen_id = %[1]s) OR (e.engelleyen_id = %[1]s AND e.engellenen_id = %[2]s))`,
		ownerCol, viewer)
}

// suspendedExists is the SQL for "ownerCol is suspended from Discover".
func suspendedExists(ownerCol string) string {
	return fmt.Sprintf(`EXISTS (SELECT 1 FROM sosyal.askiya_alma a WHERE a.kullanici_id = %s)`, ownerCol)
}

// relationGate is the SQL gate every Discover read path applies for content
// owned by ownerCol: no block in either direction, and the owner is not
// suspended (unless the viewer is the owner).
func relationGate(ownerCol, viewer string) string {
	return fmt.Sprintf(`(NOT %[1]s AND (%[2]s = %[3]s OR NOT %[4]s))`,
		blockExists(ownerCol, viewer), ownerCol, viewer, suspendedExists(ownerCol))
}

// visibilityCondition is the SQL counterpart of canSee. alias is the
// publication table's alias, viewer is the viewer ID parameter (e.g. "$1").
// Both are constant strings; user input never enters here.
func visibilityCondition(alias, viewer string, detail bool) string {
	link := ""
	removed := fmt.Sprintf("%[1]s.kaldirilma IS NULL OR (%[1]s.sahip_id = %[2]s)", alias, viewer)
	if detail {
		link = fmt.Sprintf(" OR %s.gorunurluk = 'link'", alias)
		removed = fmt.Sprintf("%s.kaldirilma IS NULL", alias)
	}
	return fmt.Sprintf(`(%[1]s.silinme IS NULL AND (%[1]s.sahip_id = %[2]s OR (%[1]s.durum = 'yayinda' AND (%[1]s.gorunurluk = 'herkes'%[3]s OR (%[1]s.gorunurluk = 'takipciler' AND EXISTS (SELECT 1 FROM sosyal.takip gt WHERE gt.takipci_id = %[2]s AND gt.takip_edilen_id = %[1]s.sahip_id))))) AND %[4]s AND (%[5]s))`,
		alias, viewer, link, relationGate(alias+".sahip_id", viewer), removed)
}
