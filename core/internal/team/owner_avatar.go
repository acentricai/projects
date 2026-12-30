package team

import (
	"database/sql"
	"errors"

	"github.com/acentricai/projects/core/internal/problem"
	"github.com/acentricai/projects/core/internal/store"
)

func OwnerPicture(tx *store.Tx, version string) (data []byte, err error) {
	err = tx.QueryRow(`SELECT picture FROM owner WHERE avatar=? AND picture IS NOT NULL`, version).Scan(&data)
	if errors.Is(err, sql.ErrNoRows) {
		err = problem.NotFound.Errorf("no such picture")
	}
	return data, err
}
