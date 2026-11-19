-- Blocks, suspensions, terms acceptance, moderation log and report status
-- (native 15a). Additive and idempotent.
-- A stuck lock must fail the boot, not stall the live API.
SET LOCAL lock_timeout = '5s';

CREATE TABLE IF NOT EXISTS sosyal.engel (
    engelleyen_id uuid NOT NULL,
    engellenen_id uuid NOT NULL,
    olusturma     timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (engelleyen_id, engellenen_id),
    CHECK (engelleyen_id <> engellenen_id)
);
CREATE INDEX IF NOT EXISTS engel_engellenen_idx ON sosyal.engel (engellenen_id);

CREATE TABLE IF NOT EXISTS sosyal.askiya_alma (
    kullanici_id uuid PRIMARY KEY,
    baslangic    timestamptz NOT NULL DEFAULT now(),
    admin_eposta text,
    neden        text NOT NULL DEFAULT '' CHECK (char_length(neden) <= 500)
);

CREATE TABLE IF NOT EXISTS sosyal.kosul_onayi (
    kullanici_id uuid PRIMARY KEY,
    surum        text NOT NULL,
    onay_zamani  timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE IF NOT EXISTS sosyal.moderasyon_kaydi (
    id                   uuid PRIMARY KEY,
    admin_eposta         text NOT NULL,
    eylem                text NOT NULL CHECK (eylem IN
        ('kaldir', 'asilsiz', 'kapat', 'profil_temizle', 'kullanici_adi_sifirla', 'askiya_al', 'askidan_cikar')),
    hedef_turu           text,
    hedef_id             uuid,
    hedef_kullanici_id   uuid,
    "not"                text NOT NULL DEFAULT '' CHECK (char_length("not") <= 500),
    olusturma            timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS moderasyon_kaydi_kullanici_idx
    ON sosyal.moderasyon_kaydi (hedef_kullanici_id, olusturma DESC);
CREATE INDEX IF NOT EXISTS moderasyon_kaydi_olusturma_idx
    ON sosyal.moderasyon_kaydi (olusturma);

ALTER TABLE sosyal.yayin
    ADD COLUMN IF NOT EXISTS kaldirilma timestamptz,
    ADD COLUMN IF NOT EXISTS dosya_temizlendi boolean NOT NULL DEFAULT false;

ALTER TABLE sosyal.yorum
    ADD COLUMN IF NOT EXISTS kaldirilma timestamptz;

ALTER TABLE sosyal.sikayet
    ADD COLUMN IF NOT EXISTS durum    text NOT NULL DEFAULT 'acik',
    ADD COLUMN IF NOT EXISTS sonuc    text,
    ADD COLUMN IF NOT EXISTS kapatan  text,
    ADD COLUMN IF NOT EXISTS kapanma  timestamptz;

ALTER TABLE sosyal.sikayet DROP CONSTRAINT IF EXISTS sikayet_durum_check;
ALTER TABLE sosyal.sikayet ADD CONSTRAINT sikayet_durum_check CHECK (durum IN ('acik', 'kapali'));
ALTER TABLE sosyal.sikayet DROP CONSTRAINT IF EXISTS sikayet_sonuc_check;
ALTER TABLE sosyal.sikayet ADD CONSTRAINT sikayet_sonuc_check
    CHECK (sonuc IN ('kaldirildi', 'asilsiz', 'hedef_silindi'));
ALTER TABLE sosyal.sikayet DROP CONSTRAINT IF EXISTS sikayet_durum_sonuc_check;
ALTER TABLE sosyal.sikayet ADD CONSTRAINT sikayet_durum_sonuc_check
    CHECK ((durum = 'acik') = (sonuc IS NULL));

ALTER TABLE sosyal.sikayet DROP CONSTRAINT IF EXISTS sikayet_hedef_turu_check;
ALTER TABLE sosyal.sikayet ADD CONSTRAINT sikayet_hedef_turu_check
    CHECK (hedef_turu IN ('yayin', 'yorum', 'profil'));

ALTER TABLE sosyal.sikayet ALTER COLUMN yayin_id DROP NOT NULL;
ALTER TABLE sosyal.sikayet DROP CONSTRAINT IF EXISTS sikayet_yayin_id_profil_check;
ALTER TABLE sosyal.sikayet ADD CONSTRAINT sikayet_yayin_id_profil_check
    CHECK ((hedef_turu = 'profil') = (yayin_id IS NULL));

ALTER TABLE sosyal.sikayet DROP CONSTRAINT IF EXISTS sikayet_bildiren_id_hedef_turu_hedef_id_key;
CREATE UNIQUE INDEX IF NOT EXISTS sikayet_acik_tekil
    ON sosyal.sikayet (bildiren_id, hedef_turu, hedef_id) WHERE durum = 'acik';
CREATE INDEX IF NOT EXISTS sikayet_durum_hedef_idx
    ON sosyal.sikayet (durum, hedef_turu, hedef_id);
