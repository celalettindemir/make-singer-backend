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

// r2Result counts what a migrateR2 run did.
type r2Result struct {
	migrated, current, deleted, legacyLeft, failed int
}

// migrateR2 has two modes. Default: every publication still on sosyal/ keys
// is migrated per row: verify the sources, copy each object and check its
// size, then update the row in one statement. It NEVER deletes: rollback
// restores the DB from backup, so the old objects must stay until the
// window is confirmed. With deleteOld it only removes legacy objects whose
// row is already on social/ and whose social/ twin exists with the same size.
// Rows that stay on sosyal/ (objects missing, or deleteOld on a legacy row)
// are counted in legacyLeft.
func migrateR2(ctx context.Context, pool *pgxpool.Pool, st Storage, dryRun, deleteOld bool, out io.Writer) (r2Result, error) {
	var res r2Result
	rows, err := pool.Query(ctx, `SELECT id::text, master_key, preview_key, stem_list FROM social.publications ORDER BY created_at, id`)
	if err != nil {
		return res, fmt.Errorf("list publications: %w", err)
	}
	var pubs []pubRow
	for rows.Next() {
		var r pubRow
		if err := rows.Scan(&r.id, &r.masterKey, &r.previewKey, &r.stemRaw); err != nil {
			rows.Close()
			return res, fmt.Errorf("read publication: %w", err)
		}
		pubs = append(pubs, r)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return res, err
	}

	for _, r := range pubs {
		if err := ctx.Err(); err != nil {
			return res, err
		}
		var stems []map[string]any
		if len(r.stemRaw) > 0 {
			if err := json.Unmarshal(r.stemRaw, &stems); err != nil {
				fmt.Fprintf(out, "publication %s: stem_list is not a JSON array: %v\n", r.id, err)
				res.failed++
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
		if deleteOld {
			if legacy {
				fmt.Fprintf(out, "publication %s: still on sosyal/, nothing deleted\n", r.id)
				res.legacyLeft++
				continue
			}
			n, err := deleteLegacyTwins(ctx, st, keys, dryRun, out, r.id)
			if err != nil {
				fmt.Fprintf(out, "publication %s: delete old: %v\n", r.id, err)
				res.failed++
				continue
			}
			res.deleted += n
			continue
		}
		if !legacy {
			res.current++
			continue
		}
		status, err := migrateRow(ctx, pool, st, r, stems, keys, dryRun, out)
		switch {
		case err != nil:
			fmt.Fprintf(out, "publication %s: %v\n", r.id, err)
			res.failed++
		case status == "missing":
			res.legacyLeft++
		default:
			res.migrated++
		}
	}
	if deleteOld {
		verb := "deleted"
		if dryRun {
			verb = "would delete"
		}
		fmt.Fprintf(out, "r2 --delete-old: %s %d old object(s), rows still on sosyal/ %d, failed %d\n", verb, res.deleted, res.legacyLeft, res.failed)
	} else {
		verb := "migrated"
		if dryRun {
			verb = "would migrate"
		}
		fmt.Fprintf(out, "r2: %s %d, already current %d, left on sosyal/ (objects missing) %d, failed %d\n",
			verb, res.migrated, res.current, res.legacyLeft, res.failed)
	}
	if res.legacyLeft > 0 {
		fmt.Fprintf(out, "WARNING: %d publication(s) remain on sosyal/ keys\n", res.legacyLeft)
	}
	return res, nil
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

// deleteLegacyTwins deletes the legacy twin of each key already on social/,
// only when the new object exists and has the same size as the old one. It is
// the only delete path of the command. It returns the number of old objects
// deleted (or that would be, in a dry run).
func deleteLegacyTwins(ctx context.Context, st Storage, keys []string, dryRun bool, out io.Writer, id string) (int, error) {
	n := 0
	for _, k := range keys {
		o := oldKey(k)
		if o == k {
			continue
		}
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
			fmt.Fprintf(out, "publication %s: would delete %s\n", id, o)
			continue
		}
		if err := st.Delete(ctx, o); err != nil {
			return n, err
		}
		fmt.Fprintf(out, "publication %s: deleted %s\n", id, o)
	}
	return n, nil
}
