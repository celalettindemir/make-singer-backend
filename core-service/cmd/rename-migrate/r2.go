package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"sort"
	"strings"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/makeasinger/api/internal/client"
	"github.com/makeasinger/api/internal/social"
)

const (
	legacyPrefix   = "sosyal/"
	currentPrefix  = "social/"
	legacyPreview  = "onizleme.mp3"
	currentPreview = "preview.mp3"
)

// newKey maps a legacy publication key to its English key: the prefix and the
// preview file name change, every other segment stays. The result is built
// with the shared key builders so the new names are defined in one place.
// Keys that are not legacy publication keys come back unchanged.
func newKey(old string) (string, error) {
	if !strings.HasPrefix(old, legacyPrefix) {
		return old, nil
	}
	parts := strings.Split(strings.TrimPrefix(old, legacyPrefix), "/")
	id, rest := parts[0], parts[1:]
	if len(rest) == 1 && rest[0] == legacyPreview {
		return social.PreviewDestKey(id)
	}
	return client.SocialKey(id, rest...)
}

// oldKey is the legacy twin of a social key (used by --delete-old). Keys that
// are not under a social publication prefix come back unchanged.
func oldKey(cur string) string {
	segs := strings.SplitN(cur, "/", 3)
	if len(segs) < 3 {
		return cur
	}
	prefix, err := client.SocialPrefix(segs[1])
	if err != nil || !strings.HasPrefix(cur, prefix) {
		return cur
	}
	rest := strings.TrimPrefix(cur, prefix)
	if preview, err := social.PreviewDestKey(segs[1]); err == nil && cur == preview {
		rest = legacyPreview
	}
	return legacyPrefix + segs[1] + "/" + rest
}

type pubRow struct {
	id         string
	masterKey  *string
	previewKey *string
	stemRaw    []byte
	// live is false for rows whose files are never served again: soft
	// deleted (deleted_at set) or removed with files already cleaned.
	live bool
}

// keys returns the stored keys of the row in a stable order, with the stem
// list decoded loosely so unknown stem fields survive the rewrite.
func (r pubRow) keys(stems []map[string]any) []string {
	var ks []string
	if r.masterKey != nil && *r.masterKey != "" {
		ks = append(ks, *r.masterKey)
	}
	if r.previewKey != nil && *r.previewKey != "" {
		ks = append(ks, *r.previewKey)
	}
	for _, s := range stems {
		if k, ok := s["objectKey"].(string); ok && k != "" {
			ks = append(ks, k)
		}
	}
	return ks
}

func hasLegacyKey(keys []string) bool {
	for _, k := range keys {
		if strings.HasPrefix(k, legacyPrefix) {
			return true
		}
	}
	return false
}

// loadPublications reads every publication row.
func loadPublications(ctx context.Context, pool *pgxpool.Pool) ([]pubRow, error) {
	rows, err := pool.Query(ctx, `
		SELECT id::text, master_key, preview_key, stem_list, (deleted_at IS NULL AND NOT files_cleaned)
		  FROM social.publications ORDER BY created_at, id`)
	if err != nil {
		return nil, fmt.Errorf("list publications: %w", err)
	}
	defer rows.Close()
	var pubs []pubRow
	for rows.Next() {
		var r pubRow
		if err := rows.Scan(&r.id, &r.masterKey, &r.previewKey, &r.stemRaw, &r.live); err != nil {
			return nil, fmt.Errorf("read publication: %w", err)
		}
		pubs = append(pubs, r)
	}
	return pubs, rows.Err()
}

func decodeStems(r pubRow) ([]map[string]any, error) {
	var stems []map[string]any
	if len(r.stemRaw) > 0 {
		if err := json.Unmarshal(r.stemRaw, &stems); err != nil {
			return nil, fmt.Errorf("stem_list is not a JSON array: %w", err)
		}
	}
	return stems, nil
}

// migrateR2 migrates every live publication still on sosyal/ keys, per row:
// verify the sources, copy each object and check its size, then update the
// row in one statement. A source that is gone while its social/ copy exists
// counts as already copied. It NEVER deletes: rollback restores the DB from
// backup, so the old objects must stay until the window is confirmed (then
// --delete-old). Rows that are never served again (soft deleted, or removed
// with files cleaned) are skipped: their objects are deleted or about to be,
// and --delete-old sweeps whatever is left under sosyal/. A live row whose
// old and new objects are both missing fails the run.
func migrateR2(ctx context.Context, pool *pgxpool.Pool, st Storage, dryRun bool, out io.Writer) error {
	pubs, err := loadPublications(ctx, pool)
	if err != nil {
		return err
	}
	var migrated, current, skippedDeleted, missing, failed int
	for _, r := range pubs {
		if err := ctx.Err(); err != nil {
			return err
		}
		stems, err := decodeStems(r)
		if err != nil {
			fmt.Fprintf(out, "publication %s: %v\n", r.id, err)
			failed++
			continue
		}
		keys := r.keys(stems)
		if !hasLegacyKey(keys) {
			current++
			continue
		}
		if !r.live {
			skippedDeleted++
			continue
		}
		status, err := migrateRow(ctx, pool, st, r, stems, keys, dryRun, out)
		switch {
		case err != nil:
			fmt.Fprintf(out, "publication %s: %v\n", r.id, err)
			failed++
		case status == "missing":
			missing++
		default:
			migrated++
		}
	}
	verb := "migrated"
	if dryRun {
		verb = "would migrate"
	}
	fmt.Fprintf(out, "r2: %s %d, already current %d, skipped (deleted) %d, missing %d, failed %d\n",
		verb, migrated, current, skippedDeleted, missing, failed)
	if failed > 0 || missing > 0 {
		return fmt.Errorf("%d live publication(s) failed and %d have objects missing under both sosyal/ and social/; fix and re-run", failed, missing)
	}
	return nil
}

// deleteOldR2 deletes every object under the legacy prefix, after checking
// that no live row still needs one: each live row must point only at social/
// keys, and wherever a legacy twin exists its social/ copy must exist with
// the same size. It lists the prefix instead of walking rows, so it also
// removes the objects of deleted and removed content, orphans of rows stuck
// in preparing and objects a delete path missed during the window. It
// deletes nothing while any live row blocks it.
func deleteOldR2(ctx context.Context, pool *pgxpool.Pool, st Storage, dryRun bool, out io.Writer) error {
	pubs, err := loadPublications(ctx, pool)
	if err != nil {
		return err
	}
	var blockers []string
	for _, r := range pubs {
		if err := ctx.Err(); err != nil {
			return err
		}
		if !r.live {
			continue
		}
		stems, err := decodeStems(r)
		if err != nil {
			blockers = append(blockers, fmt.Sprintf("%s (%v)", r.id, err))
			continue
		}
		reason, err := liveRowBlocks(ctx, st, r.keys(stems))
		if err != nil {
			return fmt.Errorf("publication %s: %w", r.id, err)
		}
		if reason != "" {
			blockers = append(blockers, fmt.Sprintf("%s (%s)", r.id, reason))
		}
	}
	if len(blockers) > 0 {
		for _, b := range blockers {
			fmt.Fprintf(out, "blocking live publication %s\n", b)
		}
		return fmt.Errorf("--delete-old refused, nothing deleted: %d live publication(s) still need objects under %s (run r2 first): %s",
			len(blockers), legacyPrefix, strings.Join(blockers, ", "))
	}

	keys, err := st.List(ctx, legacyPrefix)
	if err != nil {
		return fmt.Errorf("list %s: %w", legacyPrefix, err)
	}
	deleted := 0
	for _, k := range keys {
		if err := ctx.Err(); err != nil {
			return err
		}
		if !strings.HasPrefix(k, legacyPrefix) {
			continue
		}
		if dryRun {
			deleted++
			continue
		}
		if err := st.Delete(ctx, k); err != nil {
			return fmt.Errorf("delete %s (after %d deleted; re-run): %w", k, deleted, err)
		}
		deleted++
	}
	verb := "deleted"
	if dryRun {
		verb = "would delete"
	}
	fmt.Fprintf(out, "r2 --delete-old: %s %d object(s) under %s\n", verb, deleted, legacyPrefix)
	return nil
}

// liveRowBlocks returns why a live row still needs its legacy objects, or ""
// when deleting everything under sosyal/ loses nothing it serves.
func liveRowBlocks(ctx context.Context, st Storage, keys []string) (string, error) {
	for _, k := range keys {
		if strings.HasPrefix(k, legacyPrefix) {
			return "still points at " + k, nil
		}
		o := oldKey(k)
		if o == k {
			continue
		}
		osz, ook, err := st.Size(ctx, o)
		if err != nil {
			return "", err
		}
		if !ook {
			continue
		}
		nsz, nok, err := st.Size(ctx, k)
		if err != nil {
			return "", err
		}
		if !nok {
			return k + " is missing while " + o + " exists", nil
		}
		if nsz != osz {
			return fmt.Sprintf("%s size %d differs from %s size %d", k, nsz, o, osz), nil
		}
	}
	return "", nil
}

// migrateRow handles one publication that still has a sosyal/ key.
func migrateRow(ctx context.Context, pool *pgxpool.Pool, st Storage, r pubRow, stems []map[string]any, keys []string, dryRun bool, out io.Writer) (string, error) {
	// Distinct (old -> new) pairs for the keys that need moving.
	moves := map[string]string{}
	for _, k := range keys {
		if strings.HasPrefix(k, legacyPrefix) {
			nk, err := newKey(k)
			if err != nil {
				return "", fmt.Errorf("cannot derive the new key of %s: %w", k, err)
			}
			moves[k] = nk
		}
	}
	olds := make([]string, 0, len(moves))
	for k := range moves {
		olds = append(olds, k)
	}
	sort.Strings(olds)

	// Preflight: every source must exist (or already have its copy), else the
	// row is reported and left untouched.
	sizes := map[string]int64{}
	for _, o := range olds {
		sz, ok, err := st.Size(ctx, o)
		if err != nil {
			return "", err
		}
		if !ok {
			dsz, dok, derr := st.Size(ctx, moves[o])
			if derr != nil {
				return "", derr
			}
			if !dok {
				fmt.Fprintf(out, "publication %s: object %s is missing in R2, skipped\n", r.id, o)
				return "missing", nil
			}
			sz = dsz
		}
		sizes[o] = sz
	}
	if dryRun {
		fmt.Fprintf(out, "publication %s: would copy %d object(s)\n", r.id, len(olds))
		return "ok", nil
	}

	// 1. Copy, verifying the size of the result.
	for _, o := range olds {
		n := moves[o]
		if dsz, ok, err := st.Size(ctx, n); err != nil {
			return "", err
		} else if ok && dsz == sizes[o] {
			continue
		}
		if err := st.Copy(ctx, o, n); err != nil {
			return "", fmt.Errorf("copy %s: %w", o, err)
		}
		dsz, ok, err := st.Size(ctx, n)
		if err != nil {
			return "", err
		}
		if !ok || dsz != sizes[o] {
			return "", fmt.Errorf("copy of %s did not verify (size %d, want %d)", o, dsz, sizes[o])
		}
	}

	// 2. One UPDATE, guarded by the values we read so a concurrent change is
	// never overwritten.
	for _, s := range stems {
		if k, ok := s["objectKey"].(string); ok {
			if nk, ok := moves[k]; ok {
				s["objectKey"] = nk
			}
		}
	}
	newStems, err := json.Marshal(nonNilStems(stems))
	if err != nil {
		return "", err
	}
	var master, preview *string
	if r.masterKey != nil {
		m := *r.masterKey
		if nk, ok := moves[m]; ok {
			m = nk
		}
		master = &m
	}
	if r.previewKey != nil {
		p := *r.previewKey
		if nk, ok := moves[p]; ok {
			p = nk
		}
		preview = &p
	}
	tag, err := pool.Exec(ctx, `
		UPDATE social.publications
		   SET master_key = $2, preview_key = $3, stem_list = $4::jsonb
		 WHERE id = $1
		   AND master_key IS NOT DISTINCT FROM $5
		   AND preview_key IS NOT DISTINCT FROM $6
		   AND stem_list = $7::jsonb`,
		r.id, master, preview, string(newStems), r.masterKey, r.previewKey, string(r.stemRaw))
	if err != nil {
		return "", fmt.Errorf("update row: %w", err)
	}
	if tag.RowsAffected() != 1 {
		return "", fmt.Errorf("row changed while migrating, re-run")
	}

	fmt.Fprintf(out, "publication %s: copied %d object(s), old ones kept\n", r.id, len(olds))
	return "ok", nil
}

func nonNilStems(s []map[string]any) []map[string]any {
	if s == nil {
		return []map[string]any{}
	}
	return s
}
