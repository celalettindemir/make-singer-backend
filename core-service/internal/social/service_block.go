package social

import "context"

// SetBlock is PUT (block=true) and DELETE (false) /profiller/{ad}/engel.
// The target is found with the plain username lookup (no relation gate), so a
// block can always be removed and nothing reveals who blocked the caller.
// Blocking or unblocking oneself is ErrSelfBlock; a malformed or unknown name
// is ErrNotFound. The caller needs no profile. Repeating is safe.
func (s *Service) SetBlock(ctx context.Context, userID, username string, block bool) error {
	id, err := parseUserID(userID)
	if err != nil {
		return err
	}
	if !ValidUsername(username) {
		return ErrNotFound
	}
	p, err := s.store.GetProfileByUsername(ctx, username)
	if err != nil {
		return err
	}
	if p.UserID == id {
		return ErrSelfBlock
	}
	if block {
		return s.store.Block(ctx, id, p.UserID)
	}
	return s.store.Unblock(ctx, id, p.UserID)
}

// Blocked is GET /engellenenler: the caller's own blocks, newest first.
func (s *Service) Blocked(ctx context.Context, userID, rawCursor string) (*Page[BlockedProfile], error) {
	id, err := parseUserID(userID)
	if err != nil {
		return nil, err
	}
	cursor, err := decodeTimeCursor(rawCursor)
	if err != nil {
		return nil, err
	}
	items, err := s.store.ListBlocked(ctx, id, cursor, defaultPageSize+1)
	if err != nil {
		return nil, err
	}
	page := &Page[BlockedProfile]{Items: items}
	if len(items) > defaultPageSize {
		page.Items = items[:defaultPageSize]
		last := page.Items[defaultPageSize-1]
		page.NextCursor = encodeCursor(TimeCursor{T: last.BlockedAt, ID: last.userID})
	}
	return page, nil
}
