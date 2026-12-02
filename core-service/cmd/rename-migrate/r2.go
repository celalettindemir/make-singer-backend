package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"sort"
	"strings"

	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	legacyPrefix   = "sosyal/"
	currentPrefix  = "social/"
	legacyPreview  = "onizleme.mp3"
	currentPreview = "preview.mp3"
)

// newKey maps a legacy publication key to its English key: the prefix and the
// preview file name change, every other segment stays. Keys that are not
// legacy publication keys come back unchanged.
func newKey(old string) string {
	if !strings.HasPrefix(old, legacyPrefix) {
		return old
	}
	k := currentPrefix + strings.TrimPrefix(old, legacyPrefix)
	if strings.HasSuffix(k, "/"+legacyPreview) {
		k = strings.TrimSuffix(k, legacyPreview) + currentPreview
	}
	return k
}

// oldKey is the reverse of newKey, used to find leftovers of a run that
// crashed after the row update but before the old objects were deleted.
func oldKey(cur string) string {
	if !strings.HasPrefix(cur, currentPrefix) {
		return cur
	}
	k := legacyPrefix + strings.TrimPrefix(cur, currentPrefix)
	if strings.HasSuffix(k, "/"+currentPreview) {
		k = strings.TrimSuffix(k, currentPreview) + legacyPreview
	}
	return k
}

type pubRow struct {
	id         string
	masterKey  *string
	previewKey *string
	stemRaw    []byte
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

// migrateR2 moves every publication still on sosyal/ keys. Per row: verify the
// sources, copy each object and check its size, update the row in one
// statement, and only then delete the old objects. Rows already on social/
// are only checked for leftover old objects (a crash between update and
// delete). It returns the number of rows that could not be migrated.
func migrateR2(ctx context.Context, pool *pgxpool.Pool, st Storage, dryRun bool, out io.Writer) (int, error) {
	rows, err := pool.Query(ctx, `SELECT id::text, master_key, preview_key, stem_list FROM social.publications ORDER BY created_at, id`)
	if err != nil {
		return 0, fmt.Errorf("list publications: %w", err)
	}
	var pubs []pubRow
	for rows.Next() {
		var r pubRow
		if err := rows.Scan(&r.id, &r.masterKey, &r.previewKey, &r.stemRaw); err != nil {
			rows.Close()
			return 0, fmt.Errorf("read publication: %w", err)
		}
		pubs = append(pubs, r)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}

	var migrated, skipped, cleaned, failed, missing int
	for _, r := range pubs {
		var stems []map[string]any
		if len(r.stemRaw) > 0 {
			if err := json.Unmarshal(r.stemRaw, &stems); err != nil {
				fmt.Fprintf(out, "publication %s: stem_list is not a JSON array: %v\n", r.id, err)
				failed++
				continue
			}
		}
		keys := r.keys(stems)
		legacy := false
		for _, k := range keys {
			if strings.HasPrefix(k, legacyPrefix) {
				legacy = true
			}
		}
		if !legacy {
			n, err := cleanupLeftovers(ctx, st, keys, dryRun, out, r.id)
			if err != nil {
				fmt.Fprintf(out, "publication %s: leftover cleanup: %v\n", r.id, err)
				failed++
				continue
			}
			if n > 0 {
				cleaned++
			} else {
				skipped++
			}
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
	fmt.Fprintf(out, "r2: %s %d, already current %d, leftovers cleaned %d, skipped (objects missing) %d, failed %d\n",
		verb, migrated, skipped, cleaned, missing, failed)
	return failed, nil
}

// migrateRow handles one publication that still has a sosyal/ key.
func migrateRow(ctx context.Context, pool *pgxpool.Pool, st Storage, r pubRow, stems []map[string]any, keys []string, dryRun bool, out io.Writer) (string, error) {
	// Distinct (old -> new) pairs for the keys that need moving.
	moves := map[string]string{}
	for _, k := range keys {
		if strings.HasPrefix(k, legacyPrefix) {
			moves[k] = newKey(k)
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
		fmt.Fprintf(out, "publication %s: would move %d object(s)\n", r.id, len(olds))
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
			s["objectKey"] = newKey(k)
		}
	}
	newStems, err := json.Marshal(nonNilStems(stems))
	if err != nil {
		return "", err
	}
	var master, preview *string
	if r.masterKey != nil {
		m := newKey(*r.masterKey)
		master = &m
	}
	if r.previewKey != nil {
		p := newKey(*r.previewKey)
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

	// 3. Delete the old objects (copies are verified above).
	for _, o := range olds {
		if err := st.Delete(ctx, o); err != nil {
			return "", fmt.Errorf("delete %s (row already updated; re-run removes it): %w", o, err)
		}
	}
	fmt.Fprintf(out, "publication %s: moved %d object(s)\n", r.id, len(olds))
	return "ok", nil
}

func nonNilStems(s []map[string]any) []map[string]any {
	if s == nil {
		return []map[string]any{}
	}
	return s
}

// cleanupLeftovers deletes legacy twins of keys already on social/ when the
// twin still exists with the same size as the verified new object. It returns
// the number of leftovers handled.
func cleanupLeftovers(ctx context.Context, st Storage, keys []string, dryRun bool, out io.Writer, id string) (int, error) {
	n := 0
	for _, k := range keys {
		if !strings.HasPrefix(k, currentPrefix) {
			continue
		}
		o := oldKey(k)
		osz, ook, err := st.Size(ctx, o)
		if err != nil {
			return n, err
		}
		if !ook {
			continue
		}
		nsz, nok, err := st.Size(ctx, k)
		if err != nil {
			return n, err
		}
		if !nok || nsz != osz {
			continue
		}
		n++
		if dryRun {
			fmt.Fprintf(out, "publication %s: would delete leftover %s\n", id, o)
			continue
		}
		if err := st.Delete(ctx, o); err != nil {
			return n, err
		}
		fmt.Fprintf(out, "publication %s: deleted leftover %s\n", id, o)
	}
	return n, nil
}
