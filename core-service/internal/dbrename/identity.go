package dbrename

import (
	"context"

	"github.com/jackc/pgx/v5"
)

// legacyClientID is the OIDC client id before the English rename.
const legacyClientID = "makesinger-mobil"

func init() {
	register(step{
		name: "identity",
		detect: func(ctx context.Context, tx pgx.Tx) (bool, error) {
			return tableExists(ctx, tx, "public.federe_kimlikler")
		},
		apply: func(ctx context.Context, tx pgx.Tx) error {
			for _, stmt := range []string{
				`ALTER TABLE public.federe_kimlikler RENAME TO federated_identities`,
				`ALTER TABLE public.federated_identities RENAME COLUMN saglayici TO provider`,
				`ALTER TABLE public.federated_identities RENAME CONSTRAINT federe_kimlikler_pkey TO federated_identities_pkey`,
				`ALTER TABLE public.federated_identities RENAME CONSTRAINT federe_kimlikler_user_id_fkey TO federated_identities_user_id_fkey`,
				`ALTER INDEX public.federe_kimlikler_user_idx RENAME TO federated_identities_user_idx`,
				`ALTER INDEX public.federe_kimlikler_user_saglayici_key RENAME TO federated_identities_user_provider_key`,
			} {
				if _, err := tx.Exec(ctx, stmt); err != nil {
					return err
				}
			}
			return nil
		},
		versions: map[string]string{
			"001_kullanici.sql":      "001_users.sql",
			"002_refresh_indeks.sql": "002_refresh_index.sql",
			"003_federe_kimlik.sql":  "003_federated_identities.sql",
		},
	})
}

// clientIDStep moves existing refresh tokens to the configured client id, so
// sessions survive the rename of the OIDC client (makesinger-mobil ->
// makesinger-mobile). Both client_id and audience are rewritten: a refresh
// copies the stored audience into the new access token's aud claim, and the
// verifier rejects the old id. It is built per Run because the id is
// configuration. The UPDATE is idempotent; the step does nothing when no
// legacy row is left or on a fresh database, where refresh_tokens does not
// exist yet.
func clientIDStep(clientID string) step {

	return step{
		name: "clientID",
		detect: func(ctx context.Context, tx pgx.Tx) (bool, error) {
			if clientID == "" || clientID == legacyClientID {
				return false, nil
			}
			if ok, err := tableExists(ctx, tx, "public.refresh_tokens"); err != nil || !ok {
				return false, err
			}
			var found bool
			err := tx.QueryRow(ctx,
				`SELECT EXISTS (SELECT 1 FROM public.refresh_tokens
				  WHERE client_id = $1 OR $1 = ANY(audience))`,
				legacyClientID).Scan(&found)
			return found, err
		},
		apply: func(ctx context.Context, tx pgx.Tx) error {
			_, err := tx.Exec(ctx,
				`UPDATE public.refresh_tokens
				    SET client_id = CASE WHEN client_id = $2 THEN $1 ELSE client_id END,
				        audience  = array_replace(audience, $2, $1)
				  WHERE client_id = $2 OR $2 = ANY(audience)`,
				clientID, legacyClientID)
			return err
		},
	}
}
