package panel

import (
	"database/sql"
	"errors"
)

// errChanged: the row changed under the request since it was read.
var errChanged = errors.New("changed meanwhile")

// inTx runs fn in one transaction (immediate: writers queue at the start)
// and commits only when fn succeeds.
func (s *Server) inTx(fn func(*sql.Tx) error) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := fn(tx); err != nil {
		return err
	}
	return tx.Commit()
}
