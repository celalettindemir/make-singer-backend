package dbrename

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// This file converts the credit schema (kredi -> credit). It necessarily
// holds the old Turkish names and is exempt from the legacy-name guard.
//
// Nothing here may change a user's balance. The balance is the sum of
// lots.remaining over the live lots minus accounts.debt, and the step only
// renames objects and maps stored enum values one to one; it never touches
// an amount. purchases.raw_payload is Apple/Google JSON, third-party data
// that is not rewritten.

// creditTables maps old table names to new ones (all inside the schema).
var creditTables = [][2]string{
	{"hesap", "accounts"},
	{"hareket", "movements"},
	{"eylem", "actions"},
	{"abonelik", "subscriptions"},
	{"satin_alma", "purchases"},
	{"dilim", "lots"},
	{"dilim_hareket", "lot_movements"},
	{"kampanya", "campaigns"},
	{"kampanya_katilim", "campaign_participations"},
	{"ayar", "settings"},
}

// creditSequences are the bigserial sequences; renaming a table does not
// rename them, a fresh database names them after the new table.
var creditSequences = [][2]string{
	{"hareket_id_seq", "movements_id_seq"},
	{"dilim_id_seq", "lots_id_seq"},
	{"kampanya_id_seq", "campaigns_id_seq"},
}

// creditColumns lists column renames per NEW table name.
var creditColumns = []struct {
	table string
	cols  [][2]string
}{
	{"accounts", [][2]string{
		{"kullanici_id", "user_id"}, {"magaza_token", "store_token"}, {"borc", "debt"},
		{"guncellendi", "updated_at"},
	}},
	{"movements", [][2]string{
		{"kullanici_id", "user_id"}, {"tur", "kind"}, {"sebep", "reason"}, {"olusturuldu", "created_at"},
		{"tutar", "amount"}, {"yapan", "actor"}, {"notu", "note"}, {"kampanya_id", "campaign_id"},
		{"proje_id", "project_id"}, {"kademe", "tier"},
	}},
	{"actions", [][2]string{
		{"kullanici_id", "user_id"}, {"tur", "kind"}, {"kullanim", "usage"}, {"olusturuldu", "created_at"},
	}},
	{"subscriptions", [][2]string{
		{"kullanici_id", "user_id"}, {"magaza", "store"}, {"orijinal_islem_id", "original_transaction_id"},
		{"urun", "product"}, {"durum", "status"}, {"donem_sonu", "period_end"},
		{"otomatik_yenile", "auto_renew"}, {"sonraki_dolum", "next_refill"}, {"dolum_capasi", "refill_anchor"},
		{"dolum_sayisi", "refill_count"}, {"ortam", "environment"}, {"sonraki_urun", "next_product"},
		{"ek_sure_bitis", "grace_end"},
	}},
	{"purchases", [][2]string{
		{"magaza", "store"}, {"islem_id", "transaction_id"}, {"kullanici_id", "user_id"}, {"urun", "product"},
		{"kredi", "credits"}, {"durum", "status"}, {"ortam", "environment"}, {"ham_yuk", "raw_payload"},
		{"olusturuldu", "created_at"},
	}},
	{"lots", [][2]string{
		{"kullanici_id", "user_id"}, {"kaynak", "source"}, {"ilk_miktar", "initial_amount"},
		{"kalan", "remaining"}, {"bitis", "expires_at"}, {"sure_islendi", "expiry_processed"},
		{"iade", "refunded"}, {"olusturuldu", "created_at"},
	}},
	{"lot_movements", [][2]string{
		{"hareket_id", "movement_id"}, {"dilim_id", "lot_id"},
	}},
	{"campaigns", [][2]string{
		{"ad", "name"}, {"kota", "quota"}, {"kisi_basi", "per_user"}, {"gecerlilik_gun", "validity_days"},
		{"bitis_tarihi", "end_date"}, {"durum", "status"}, {"katilan", "joined"}, {"baslangic", "started_at"},
		{"durdurma", "stopped_at"}, {"olusturan", "created_by"},
	}},
	{"campaign_participations", [][2]string{
		{"kampanya_id", "campaign_id"}, {"kullanici_id", "user_id"}, {"eposta_karma", "email_hash"},
		{"dilim_id", "lot_id"}, {"olusturuldu", "created_at"},
	}},
	{"settings", [][2]string{
		{"anahtar", "key"}, {"deger", "value"}, {"degistiren", "changed_by"}, {"degisti", "changed_at"},
	}},
}

// creditConstraints lists constraint renames: table (new name), old, new.
// Renaming a primary key or unique constraint renames its index as well.
var creditConstraints = [][3]string{
	{"accounts", "hesap_borc_check", "accounts_debt_check"},
	{"accounts", "hesap_magaza_token_key", "accounts_store_token_key"},
	{"accounts", "hesap_pkey", "accounts_pkey"},
	{"movements", "hareket_kademe_check", "movements_tier_check"},
	{"movements", "hareket_pkey", "movements_pkey"},
	{"movements", "hareket_tur_check", "movements_kind_check"},
	{"movements", "hareket_tur_ref_key", "movements_kind_ref_key"},
	{"actions", "eylem_pkey", "actions_pkey"},
	{"subscriptions", "abonelik_durum_check", "subscriptions_status_check"},
	{"subscriptions", "abonelik_pkey", "subscriptions_pkey"},
	{"subscriptions", "abonelik_urun_check", "subscriptions_product_check"},
	{"purchases", "satin_alma_magaza_islem_id_key", "purchases_store_transaction_id_key"},
	{"lots", "dilim_check", "lots_check"},
	{"lots", "dilim_ilk_miktar_check", "lots_initial_amount_check"},
	{"lots", "dilim_kaynak_check", "lots_source_check"},
	{"lots", "dilim_kaynak_ref_key", "lots_source_ref_key"},
	{"lots", "dilim_pkey", "lots_pkey"},
	{"lot_movements", "dilim_hareket_pkey", "lot_movements_pkey"},
	{"campaigns", "kampanya_durum_check", "campaigns_status_check"},
	{"campaigns", "kampanya_gecerlilik_gun_check", "campaigns_validity_days_check"},
	{"campaigns", "kampanya_kisi_basi_check", "campaigns_per_user_check"},
	{"campaigns", "kampanya_kota_check", "campaigns_quota_check"},
	{"campaigns", "kampanya_pkey", "campaigns_pkey"},
	{"campaign_participations", "kampanya_katilim_eposta_karma_key", "campaign_participations_email_hash_key"},
	{"campaign_participations", "kampanya_katilim_kullanici_id_key", "campaign_participations_user_id_key"},
	{"settings", "ayar_pkey", "settings_pkey"},
}

// creditIndexes lists the standalone index renames (old, new).
var creditIndexes = [][2]string{
	{"hareket_kullanici_idx", "movements_user_idx"},
	{"hareket_olusturuldu_idx", "movements_created_idx"},
	{"abonelik_sonraki_dolum_idx", "subscriptions_next_refill_idx"},
	{"abonelik_kullanici_idx", "subscriptions_user_idx"},
	{"satin_alma_kullanici_idx", "purchases_user_idx"},
	{"eylem_olusturuldu_idx", "actions_created_idx"},
	{"dilim_kullanici_bitis_idx", "lots_user_expires_idx"},
	{"dilim_sure_idx", "lots_expiry_idx"},
	{"kampanya_tek_aktif_idx", "campaigns_single_active_idx"},
}

// creditDroppedChecks are the constraints that mention stored values. They
// are dropped before the UPDATEs and re-added afterwards. The two partial
// indexes below are rebuilt for the same reason (their predicates).
var creditDroppedChecks = [][2]string{
	{"movements", "movements_kind_check"},
	{"subscriptions", "subscriptions_status_check"},
	{"lots", "lots_source_check"},
	{"campaigns", "campaigns_status_check"},
}

var creditDroppedIndexes = []string{"subscriptions_next_refill_idx", "campaigns_single_active_idx"}

// creditValues lists stored enum translations: table, column, old, new.
// Every value of every legacy CHECK set is mapped; the mapping is one to
// one, so UNIQUE (kind, ref) and UNIQUE (source, ref) cannot collide.
// purchases.status has no CHECK; its five values are the ones the code
// wrote (store_purchase.go).
var creditValues = [][4]string{
	{"movements", "kind", "render", "render"},
	{"movements", "kind", "render_iade", "render_refund"},
	{"movements", "kind", "soz", "lyrics"},
	{"movements", "kind", "soz_iade", "lyrics_refund"},
	{"movements", "kind", "master", "master"},
	{"movements", "kind", "master_iade", "master_refund"},
	{"movements", "kind", "kampanya", "campaign"},
	{"movements", "kind", "paket", "pack"},
	{"movements", "kind", "plan_dolum", "plan_refill"},
	{"movements", "kind", "plan_bitis", "plan_expiry"},
	{"movements", "kind", "plan_sure", "plan_lapse"},
	{"movements", "kind", "kampanya_sure", "campaign_expiry"},
	{"movements", "kind", "yonetici", "admin"},
	{"movements", "kind", "yonetici_sure", "admin_expiry"},
	{"movements", "kind", "magaza_iade", "store_refund"},
	{"subscriptions", "status", "aktif", "active"},
	{"subscriptions", "status", "odeme_sorunu", "billing_issue"},
	{"subscriptions", "status", "ek_sure", "grace"},
	{"subscriptions", "status", "bitti", "expired"},
	{"subscriptions", "status", "iade", "refunded"},
	{"lots", "source", "plan", "plan"},
	{"lots", "source", "kampanya", "campaign"},
	{"lots", "source", "paket", "pack"},
	{"lots", "source", "yonetici", "admin"},
	{"campaigns", "status", "aktif", "active"},
	{"campaigns", "status", "kota_doldu", "quota_full"},
	{"campaigns", "status", "bitti", "ended"},
	{"campaigns", "status", "durduruldu", "stopped"},
	{"purchases", "status", "isleniyor", "processing"},
	{"purchases", "status", "kredilendi", "credited"},
	{"purchases", "status", "sahipsiz", "orphaned"},
	{"purchases", "status", "kaydedildi", "recorded"},
	{"purchases", "status", "iade", "refunded"},
}

// creditRecreate re-adds what creditDroppedChecks and creditDroppedIndexes
// removed, with the same definitions as the English migrations.
var creditRecreate = []string{
	`ALTER TABLE credit.movements ADD CONSTRAINT movements_kind_check
	    CHECK (kind IN ('render', 'render_refund', 'lyrics', 'lyrics_refund', 'master', 'master_refund',
	                    'campaign', 'pack', 'plan_refill', 'plan_expiry', 'plan_lapse',
	                    'campaign_expiry', 'admin', 'admin_expiry', 'store_refund'))`,
	`ALTER TABLE credit.subscriptions ADD CONSTRAINT subscriptions_status_check
	    CHECK (status IN ('active', 'billing_issue', 'grace', 'expired', 'refunded'))`,
	`ALTER TABLE credit.lots ADD CONSTRAINT lots_source_check
	    CHECK (source IN ('plan', 'campaign', 'pack', 'admin'))`,
	`ALTER TABLE credit.campaigns ADD CONSTRAINT campaigns_status_check
	    CHECK (status IN ('active', 'quota_full', 'ended', 'stopped'))`,
	`CREATE INDEX subscriptions_next_refill_idx
	    ON credit.subscriptions (next_refill) WHERE status = 'active'`,
	`CREATE UNIQUE INDEX campaigns_single_active_idx
	    ON credit.campaigns ((true)) WHERE status = 'active'`,
}

func init() {
	register(step{
		name: "credit",
		detect: func(ctx context.Context, tx pgx.Tx) (bool, error) {
			var found bool
			err := tx.QueryRow(ctx, `SELECT to_regnamespace('kredi') IS NOT NULL`).Scan(&found)
			return found, err
		},
		apply:           applyCredit,
		migrationsTable: "credit.schema_migrations",
		versions: map[string]string{
			"001_kredi.sql":     "001_credit.sql",
			"002_indeksler.sql": "002_indexes.sql",
			"003_dilim.sql":     "003_lots.sql",
			"004_ayar.sql":      "004_settings.sql",
		},
	})
}

func applyCredit(ctx context.Context, tx pgx.Tx) error {
	exec := func(sql string) error {
		if _, err := tx.Exec(ctx, sql); err != nil {
			return fmt.Errorf("%s: %w", sql, err)
		}
		return nil
	}
	if err := exec(`ALTER SCHEMA kredi RENAME TO credit`); err != nil {
		return err
	}
	for _, t := range creditTables {
		if err := exec(fmt.Sprintf(`ALTER TABLE credit.%s RENAME TO %s`, t[0], t[1])); err != nil {
			return err
		}
	}
	for _, s := range creditSequences {
		if err := exec(fmt.Sprintf(`ALTER SEQUENCE credit.%s RENAME TO %s`, s[0], s[1])); err != nil {
			return err
		}
	}
	for _, t := range creditColumns {
		for _, c := range t.cols {
			if err := exec(fmt.Sprintf(`ALTER TABLE credit.%s RENAME COLUMN %s TO %s`,
				t.table, pgx.Identifier{c[0]}.Sanitize(), c[1])); err != nil {
				return err
			}
		}
	}
	for _, c := range creditConstraints {
		if err := exec(fmt.Sprintf(`ALTER TABLE credit.%s RENAME CONSTRAINT %s TO %s`, c[0], c[1], c[2])); err != nil {
			return err
		}
	}
	for _, i := range creditIndexes {
		if err := exec(fmt.Sprintf(`ALTER INDEX credit.%s RENAME TO %s`, i[0], i[1])); err != nil {
			return err
		}
	}

	for _, c := range creditDroppedChecks {
		if err := exec(fmt.Sprintf(`ALTER TABLE credit.%s DROP CONSTRAINT %s`, c[0], c[1])); err != nil {
			return err
		}
	}
	for _, i := range creditDroppedIndexes {
		if err := exec(`DROP INDEX credit.` + i); err != nil {
			return err
		}
	}
	for _, v := range creditValues {
		if v[2] == v[3] {
			continue
		}
		if _, err := tx.Exec(ctx,
			fmt.Sprintf(`UPDATE credit.%s SET %s = $2 WHERE %s = $1`, v[0], v[1], v[1]), v[2], v[3]); err != nil {
			return fmt.Errorf("update %s.%s %s: %w", v[0], v[1], v[2], err)
		}
	}
	for _, sql := range creditRecreate {
		if err := exec(sql); err != nil {
			return err
		}
	}
	return nil
}
