package db

import (
	"context"
	"crypto/subtle"

	"github.com/jackc/pgx/v5"
)

func (d *DB) CreateHook(ctx context.Context, account, name string) (string, string, error) {
	id, secret := Secret(), Secret()+Secret()
	err := pgx.BeginFunc(ctx, d.Pool, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `INSERT INTO hooks(id,account,name,hash)
            VALUES($1,$2,$3,$4)`, id, account, name, Hash(secret))
		if err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `INSERT INTO links(account,source,scope,identity)
            VALUES($1,'webhook',$2,$3)`, account, id, name)
		return err
	})
	return id, secret, err
}

func (d *DB) HookName(ctx context.Context, id, secret string) (string, bool) {
	var name, hash string
	err := d.QueryRow(ctx, "SELECT name,hash FROM hooks WHERE id=$1", id).Scan(&name, &hash)
	if err != nil {
		return "", false
	}
	return name, subtle.ConstantTimeCompare([]byte(hash), []byte(Hash(secret))) == 1
}

func (d *DB) Installations(ctx context.Context, account string) ([]string, error) {
	rows, err := d.Query(ctx, `SELECT scope FROM links
        WHERE account=$1 AND source='github' ORDER BY scope`, account)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}
