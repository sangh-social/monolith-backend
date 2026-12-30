package authn

import (
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/sangh-social/monolith-backend/internal/authn/internal/store"
	"github.com/sangh-social/monolith-backend/internal/platform/db"
	"github.com/sangh-social/monolith-backend/internal/platform/testdb"
)

func TestUserStatus(t *testing.T) {
	t.Parallel()
	d := testdb.New(t)
	id := uuid.New()
	require.NoError(t, d.InTx(t.Context(), func(tx *db.Tx) error {
		if _, err := tx.Exec(t.Context(), "INSERT INTO authn.users (id) VALUES ($1)", id); err != nil {
			return err
		}
		status, err := store.New(tx).UserStatus(t.Context(), id)
		require.Equal(t, "active", status, "a store works inside a transaction")
		return err
	}))

	status, err := store.New(d).UserStatus(t.Context(), id)
	require.NoError(t, err)
	require.Equal(t, "active", status)

	_, err = store.New(d).UserStatus(t.Context(), uuid.New())
	require.ErrorIs(t, err, pgx.ErrNoRows)
}
