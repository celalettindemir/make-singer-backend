package dbrename

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// This file converts the Discover schema (sosyal -> social). It necessarily
// holds the old Turkish names and is exempt from the legacy-name guard.

// socialTables maps old table names to new ones (all inside the schema).
var socialTables = [][2]string{
	{"profil", "profiles"},
	{"yayin", "publications"},
	{"begeni", "likes"},
	{"takip", "follows"},
	{"yorum", "comments"},
	{"sikayet", "reports"},
	{"engel", "blocks"},
	{"askiya_alma", "suspensions"},
	{"kosul_onayi", "terms_acceptances"},
	{"moderasyon_kaydi", "moderation_log"},
}

// socialColumns lists column renames per NEW table name.
var socialColumns = []struct {
	table string
	cols  [][2]string
}{
	{"profiles", [][2]string{
		{"kullanici_id", "user_id"}, {"kullanici_adi", "username"}, {"gorunen_ad", "display_name"},
		{"olusturma", "created_at"},
	}},
	{"publications", [][2]string{
		{"sahip_id", "owner_id"}, {"baslik", "title"}, {"aciklama", "description"}, {"tur", "genre"},
		{"ton_tonik", "key_tonic"}, {"ton_mod", "key_mode"}, {"sure_sn", "duration_sec"},
		{"gorunurluk", "visibility"}, {"altyapi_acik", "backing_enabled"}, {"yorum_acik", "comments_enabled"},
		{"sozler", "lyrics"}, {"yapi", "structure"}, {"dalga_formu", "waveform"}, {"stem_listesi", "stem_list"},
		{"hazirlik", "preparation"}, {"master_anahtari", "master_key"}, {"onizleme_anahtari", "preview_key"},
		{"kaynak_yayin_id", "source_publication_id"}, {"kaynak_baslik", "source_title"},
		{"kaynak_sahip_adi", "source_owner_username"}, {"durum", "status"}, {"olusturma", "created_at"},
		{"silinme", "deleted_at"}, {"hazirlik_baslangic", "preparation_started_at"},
		{"kaldirilma", "removed_at"}, {"dosya_temizlendi", "files_cleaned"},
	}},
	{"likes", [][2]string{
		{"kullanici_id", "user_id"}, {"yayin_id", "publication_id"}, {"olusturma", "created_at"},
	}},
	{"follows", [][2]string{
		{"takipci_id", "follower_id"}, {"takip_edilen_id", "followed_id"}, {"olusturma", "created_at"},
	}},
	{"comments", [][2]string{
		{"yayin_id", "publication_id"}, {"yazar_id", "author_id"}, {"metin", "text"}, {"zaman_ms", "time_ms"},
		{"olusturma", "created_at"}, {"silinme", "deleted_at"}, {"kaldirilma", "removed_at"},
	}},
	{"reports", [][2]string{
		{"bildiren_id", "reporter_id"}, {"hedef_turu", "target_type"}, {"hedef_id", "target_id"},
		{"yayin_id", "publication_id"}, {"neden", "reason"}, {"aciklama", "description"},
		{"olusturma", "created_at"}, {"durum", "status"}, {"sonuc", "result"}, {"kapatan", "closed_by"},
		{"kapanma", "closed_at"},
	}},
	{"blocks", [][2]string{
		{"engelleyen_id", "blocker_id"}, {"engellenen_id", "blocked_id"}, {"olusturma", "created_at"},
	}},
	{"suspensions", [][2]string{
		{"kullanici_id", "user_id"}, {"baslangic", "started_at"}, {"admin_eposta", "admin_email"},
		{"neden", "reason"},
	}},
	{"terms_acceptances", [][2]string{
		{"kullanici_id", "user_id"}, {"surum", "version"}, {"onay_zamani", "accepted_at"},
	}},
	{"moderation_log", [][2]string{
		{"admin_eposta", "admin_email"}, {"eylem", "action"}, {"hedef_turu", "target_type"},
		{"hedef_id", "target_id"}, {"hedef_kullanici_id", "target_user_id"}, {"not", "note"},
		{"olusturma", "created_at"},
	}},
}

// socialConstraints lists constraint renames: table (new name), old, new.
// Renaming a primary key or unique constraint renames its index as well.
var socialConstraints = [][3]string{
	{"suspensions", "askiya_alma_neden_check", "suspensions_reason_check"},
	{"suspensions", "askiya_alma_pkey", "suspensions_pkey"},
	{"likes", "begeni_pkey", "likes_pkey"},
	{"likes", "begeni_yayin_id_fkey", "likes_publication_id_fkey"},
	{"blocks", "engel_check", "blocks_check"},
	{"blocks", "engel_pkey", "blocks_pkey"},
	{"terms_acceptances", "kosul_onayi_pkey", "terms_acceptances_pkey"},
	{"moderation_log", "moderasyon_kaydi_eylem_check", "moderation_log_action_check"},
	{"moderation_log", "moderasyon_kaydi_not_check", "moderation_log_note_check"},
	{"moderation_log", "moderasyon_kaydi_pkey", "moderation_log_pkey"},
	{"profiles", "profil_bio_check", "profiles_bio_check"},
	{"profiles", "profil_gorunen_ad_check", "profiles_display_name_check"},
	{"profiles", "profil_kullanici_adi_check", "profiles_username_check"},
	{"profiles", "profil_kullanici_adi_key", "profiles_username_key"},
	{"profiles", "profil_pkey", "profiles_pkey"},
	{"reports", "sikayet_aciklama_check", "reports_description_check"},
	{"reports", "sikayet_durum_check", "reports_status_check"},
	{"reports", "sikayet_durum_sonuc_check", "reports_status_result_check"},
	{"reports", "sikayet_hedef_turu_check", "reports_target_type_check"},
	{"reports", "sikayet_neden_check", "reports_reason_check"},
	{"reports", "sikayet_pkey", "reports_pkey"},
	{"reports", "sikayet_sonuc_check", "reports_result_check"},
	{"reports", "sikayet_yayin_id_fkey", "reports_publication_id_fkey"},
	{"reports", "sikayet_yayin_id_profil_check", "reports_publication_id_profile_check"},
	{"follows", "takip_check", "follows_check"},
	{"follows", "takip_pkey", "follows_pkey"},
	{"publications", "yayin_aciklama_check", "publications_description_check"},
	{"publications", "yayin_baslik_check", "publications_title_check"},
	{"publications", "yayin_durum_check", "publications_status_check"},
	{"publications", "yayin_gorunurluk_check", "publications_visibility_check"},
	{"publications", "yayin_pkey", "publications_pkey"},
	{"publications", "yayin_slug_check", "publications_slug_check"},
	{"publications", "yayin_slug_key", "publications_slug_key"},
	{"publications", "yayin_sure_sn_check", "publications_duration_sec_check"},
	{"publications", "yayin_ton_mod_check", "publications_key_mode_check"},
	{"comments", "yorum_metin_check", "comments_text_check"},
	{"comments", "yorum_pkey", "comments_pkey"},
	{"comments", "yorum_yayin_id_fkey", "comments_publication_id_fkey"},
	{"comments", "yorum_zaman_ms_check", "comments_time_ms_check"},
}

// socialIndexes lists the standalone index renames (old, new).
var socialIndexes = [][2]string{
	{"yayin_sahip_idx", "publications_owner_idx"},
	{"yayin_akis_idx", "publications_feed_idx"},
	{"yayin_kaynak_idx", "publications_source_idx"},
	{"yayin_hazirlik_baslangic_idx", "publications_preparation_started_idx"},
	{"begeni_yayin_idx", "likes_publication_idx"},
	{"takip_edilen_idx", "follows_followed_idx"},
	{"yorum_yayin_idx", "comments_publication_idx"},
	{"yorum_yazar_idx", "comments_author_idx"},
	{"engel_engellenen_idx", "blocks_blocked_idx"},
	{"moderasyon_kaydi_kullanici_idx", "moderation_log_user_idx"},
	{"moderasyon_kaydi_olusturma_idx", "moderation_log_created_idx"},
	{"sikayet_acik_tekil", "reports_open_unique"},
	{"sikayet_durum_hedef_idx", "reports_status_target_idx"},
}

// socialDroppedChecks are the constraints that mention stored values. They
// are dropped before the UPDATEs and re-added afterwards. The three partial
// indexes below are rebuilt for the same reason (their predicates).
var socialDroppedChecks = [][2]string{
	{"publications", "publications_visibility_check"},
	{"publications", "publications_status_check"},
	{"reports", "reports_target_type_check"},
	{"reports", "reports_reason_check"},
	{"reports", "reports_status_check"},
	{"reports", "reports_result_check"},
	{"reports", "reports_status_result_check"},
	{"reports", "reports_publication_id_profile_check"},
	{"moderation_log", "moderation_log_action_check"},
}

var socialDroppedIndexes = []string{
	"publications_feed_idx", "publications_preparation_started_idx", "reports_open_unique",
}

// socialValues lists stored enum translations: table, column, old, new.
var socialValues = [][4]string{
	{"publications", "visibility", "herkes", "public"},
	{"publications", "visibility", "takipciler", "followers"},
	{"publications", "status", "hazirlaniyor", "preparing"},
	{"publications", "status", "yayinda", "published"},
	{"publications", "status", "hata", "failed"},
	{"reports", "target_type", "yayin", "publication"},
	{"reports", "target_type", "yorum", "comment"},
	{"reports", "target_type", "profil", "profile"},
	{"reports", "reason", "taciz", "harassment"},
	{"reports", "reason", "telif", "copyright"},
	{"reports", "reason", "uygunsuz", "inappropriate"},
	{"reports", "reason", "diger", "other"},
	{"reports", "status", "acik", "open"},
	{"reports", "status", "kapali", "closed"},
	{"reports", "result", "kaldirildi", "removed"},
	{"reports", "result", "asilsiz", "dismissed"},
	{"reports", "result", "hedef_silindi", "target_deleted"},
	{"moderation_log", "action", "kaldir", "remove"},
	{"moderation_log", "action", "asilsiz", "dismissed"},
	{"moderation_log", "action", "kapat", "close"},
	{"moderation_log", "action", "profil_temizle", "clean_profile"},
	{"moderation_log", "action", "kullanici_adi_sifirla", "reset_username"},
	{"moderation_log", "action", "askiya_al", "suspend"},
	{"moderation_log", "action", "askidan_cikar", "unsuspend"},
	{"moderation_log", "target_type", "yayin", "publication"},
	{"moderation_log", "target_type", "yorum", "comment"},
	{"moderation_log", "target_type", "profil", "profile"},
}

// socialRecreate re-adds what socialDroppedChecks and socialDroppedIndexes
// removed, with the same definitions as the English migrations.
var socialRecreate = []string{
	`ALTER TABLE social.reports ALTER COLUMN status SET DEFAULT 'open'`,
	`ALTER TABLE social.publications ADD CONSTRAINT publications_visibility_check
	    CHECK (visibility IN ('public', 'followers', 'link'))`,
	`ALTER TABLE social.publications ADD CONSTRAINT publications_status_check
	    CHECK (status IN ('preparing', 'published', 'failed'))`,
	`ALTER TABLE social.reports ADD CONSTRAINT reports_target_type_check
	    CHECK (target_type IN ('publication', 'comment', 'profile'))`,
	`ALTER TABLE social.reports ADD CONSTRAINT reports_reason_check
	    CHECK (reason IN ('spam', 'harassment', 'copyright', 'inappropriate', 'other'))`,
	`ALTER TABLE social.reports ADD CONSTRAINT reports_status_check CHECK (status IN ('open', 'closed'))`,
	`ALTER TABLE social.reports ADD CONSTRAINT reports_result_check
	    CHECK (result IN ('removed', 'dismissed', 'target_deleted'))`,
	`ALTER TABLE social.reports ADD CONSTRAINT reports_status_result_check
	    CHECK ((status = 'open') = (result IS NULL))`,
	`ALTER TABLE social.reports ADD CONSTRAINT reports_publication_id_profile_check
	    CHECK ((target_type = 'profile') = (publication_id IS NULL))`,
	`ALTER TABLE social.moderation_log ADD CONSTRAINT moderation_log_action_check CHECK (action IN
	    ('remove', 'dismissed', 'close', 'clean_profile', 'reset_username', 'suspend', 'unsuspend'))`,
	`CREATE INDEX publications_feed_idx ON social.publications (created_at DESC, id DESC)
	    WHERE deleted_at IS NULL AND status = 'published'`,
	`CREATE INDEX publications_preparation_started_idx
	    ON social.publications (preparation_started_at) WHERE status = 'preparing'`,
	`CREATE UNIQUE INDEX reports_open_unique
	    ON social.reports (reporter_id, target_type, target_id) WHERE status = 'open'`,
}

// renameKeysSQL is a recursive jsonb key renamer. It is created in pg_temp
// inside the step's transaction and dropped afterwards. It is plpgsql
// because a SQL function cannot call itself.
const renameKeysSQL = `
CREATE FUNCTION pg_temp.rename_keys(j jsonb, m jsonb) RETURNS jsonb
LANGUAGE plpgsql IMMUTABLE AS $$
BEGIN
  IF jsonb_typeof(j) = 'object' THEN
    RETURN (SELECT coalesce(jsonb_object_agg(coalesce(m ->> e.k, e.k), pg_temp.rename_keys(e.v, m)), '{}'::jsonb)
              FROM jsonb_each(j) AS e(k, v));
  ELSIF jsonb_typeof(j) = 'array' THEN
    RETURN (SELECT coalesce(jsonb_agg(pg_temp.rename_keys(a.v, m) ORDER BY a.ord), '[]'::jsonb)
              FROM jsonb_array_elements(j) WITH ORDINALITY AS a(v, ord));
  END IF;
  RETURN j;
END $$`

// socialLyricsKeys applies to lyrics and structure: tur (-> type) only
// occurs in lyrics sections and structure items, so it is not in the
// stem_list/preparation map.
const socialLyricsKeys = `{"bolumler":"sections","bolumId":"sectionId","satirlar":"lines","tur":"type","olcu":"bars"}`
const socialStemKeys = `{"enstruman":"instrument","sure":"duration","anahtar":"objectKey"}`

func init() {
	register(step{
		name: "social",
		detect: func(ctx context.Context, tx pgx.Tx) (bool, error) {
			var found bool
			err := tx.QueryRow(ctx, `SELECT to_regnamespace('sosyal') IS NOT NULL`).Scan(&found)
			return found, err
		},
		apply:           applySocial,
		migrationsTable: "social.schema_migrations",
		versions: map[string]string{
			"001_sosyal.sql":             "001_social.sql",
			"002_hazirlik_baslangic.sql": "002_preparation_started.sql",
			"003_moderasyon.sql":         "003_moderation.sql",
		},
	})
}

func applySocial(ctx context.Context, tx pgx.Tx) error {
	exec := func(sql string) error {
		if _, err := tx.Exec(ctx, sql); err != nil {
			return fmt.Errorf("%s: %w", sql, err)
		}
		return nil
	}
	if err := exec(`ALTER SCHEMA sosyal RENAME TO social`); err != nil {
		return err
	}
	for _, t := range socialTables {
		if err := exec(fmt.Sprintf(`ALTER TABLE social.%s RENAME TO %s`, t[0], t[1])); err != nil {
			return err
		}
	}
	for _, t := range socialColumns {
		for _, c := range t.cols {
			if err := exec(fmt.Sprintf(`ALTER TABLE social.%s RENAME COLUMN %s TO %s`,
				t.table, pgx.Identifier{c[0]}.Sanitize(), c[1])); err != nil {
				return err
			}
		}
	}
	for _, c := range socialConstraints {
		if err := exec(fmt.Sprintf(`ALTER TABLE social.%s RENAME CONSTRAINT %s TO %s`, c[0], c[1], c[2])); err != nil {
			return err
		}
	}
	for _, i := range socialIndexes {
		if err := exec(fmt.Sprintf(`ALTER INDEX social.%s RENAME TO %s`, i[0], i[1])); err != nil {
			return err
		}
	}

	for _, c := range socialDroppedChecks {
		if err := exec(fmt.Sprintf(`ALTER TABLE social.%s DROP CONSTRAINT %s`, c[0], c[1])); err != nil {
			return err
		}
	}
	for _, i := range socialDroppedIndexes {
		if err := exec(`DROP INDEX social.` + i); err != nil {
			return err
		}
	}
	for _, v := range socialValues {
		if _, err := tx.Exec(ctx,
			fmt.Sprintf(`UPDATE social.%s SET %s = $2 WHERE %s = $1`, v[0], v[1], v[1]), v[2], v[3]); err != nil {
			return fmt.Errorf("update %s.%s %s: %w", v[0], v[1], v[2], err)
		}
	}
	for _, sql := range socialRecreate {
		if err := exec(sql); err != nil {
			return err
		}
	}

	if err := exec(renameKeysSQL); err != nil {
		return err
	}
	for col, keys := range map[string]string{
		"lyrics": socialLyricsKeys, "structure": socialLyricsKeys,
		"stem_list": socialStemKeys, "preparation": socialStemKeys,
	} {
		if _, err := tx.Exec(ctx,
			fmt.Sprintf(`UPDATE social.publications SET %[1]s = pg_temp.rename_keys(%[1]s, $1::jsonb)`, col),
			keys); err != nil {
			return fmt.Errorf("rename %s keys: %w", col, err)
		}
	}
	return exec(`DROP FUNCTION pg_temp.rename_keys(jsonb, jsonb)`)
}
