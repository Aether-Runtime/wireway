package db

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/Aether-Runtime/wireway/event"
)

//go:embed schema.sql
var schema string

type DB struct{ *pgxpool.Pool }

func Open(ctx context.Context, url string) (*DB, error) {
	p, err := pgxpool.New(ctx, url)
	if err != nil {
		return nil, err
	}
	_, err = p.Exec(ctx, schema)
	if err != nil {
		p.Close()
		return nil, err
	}
	return &DB{p}, nil
}

func Hash(s string) string {
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:])
}

func Secret() string { return rand.Text() }

func (d *DB) Account(ctx context.Context, token string) string {
	if token == "" {
		return ""
	}
	var id string
	d.QueryRow(ctx, "SELECT account FROM tokens WHERE hash=$1", Hash(token)).Scan(&id)
	return id
}

func (d *DB) Expire(ctx context.Context) error {
	_, err := d.Exec(ctx, `WITH gone AS (DELETE FROM log WHERE received<=now()-interval '30 days' RETURNING account,seq)
 UPDATE accounts SET floor=greatest(floor,g.seq) FROM (SELECT account,max(seq) seq FROM gone GROUP BY account) g WHERE id=g.account;
 DELETE FROM deliveries WHERE received<=now()-interval '30 days';
 DELETE FROM devices WHERE expires<=now();`)
	return err
}

func (d *DB) Maintain(ctx context.Context) {
	t := time.NewTicker(time.Minute)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			d.Expire(ctx)
		}
	}
}

func (d *DB) Append(ctx context.Context, source, scope, delivery string, events []event.Event) error {
	if len(events) == 0 {
		return nil
	}
	return pgx.BeginFunc(ctx, d.Pool, func(tx pgx.Tx) error {
		result, err := tx.Exec(ctx, `INSERT INTO deliveries(source,scope,id)
            VALUES($1,$2,$3) ON CONFLICT DO NOTHING`, source, scope, delivery)
		if err != nil || result.RowsAffected() == 0 {
			return err
		}
		accounts, err := linkedAccounts(ctx, tx, source, scope)
		if err != nil {
			return err
		}
		for _, account := range accounts {
			if err := appendToLog(ctx, tx, account, events); err != nil {
				return err
			}
		}
		return nil
	})
}

func linkedAccounts(ctx context.Context, tx pgx.Tx, source, scope string) ([]string, error) {
	rows, err := tx.Query(ctx, `SELECT account FROM links
        WHERE source=$1 AND scope=$2 ORDER BY account`, source, scope)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

func appendToLog(ctx context.Context, tx pgx.Tx, account string, events []event.Event) error {
	var last int64
	err := tx.QueryRow(ctx, "UPDATE accounts SET seq=seq+$1 WHERE id=$2 RETURNING seq", len(events), account).Scan(&last)
	if err != nil {
		return err
	}
	first := last - int64(len(events)) + 1
	for i, e := range events {
		body, err := json.Marshal(e)
		if err != nil {
			return err
		}
		_, err = tx.Exec(ctx, "INSERT INTO log(account,seq,body) VALUES($1,$2,$3)", account, first+int64(i), body)
		if err != nil {
			return err
		}
	}
	return nil
}

func (d *DB) StreamFloor(ctx context.Context, account string) (int64, error) {
	var floor int64
	err := d.QueryRow(ctx, `SELECT greatest(floor,coalesce((
        SELECT max(seq) FROM log WHERE account=$1 AND received<=now()-interval '30 days'
    ),0)) FROM accounts WHERE id=$1`, account).Scan(&floor)
	return floor, err
}

const BatchSize = 64

func (d *DB) Read(ctx context.Context, id string, after int64) ([]event.Message, error) {
	rows, err := d.Query(ctx, `SELECT seq,body FROM log
        WHERE account=$1 AND seq>$2 AND received>now()-interval '30 days'
        ORDER BY seq LIMIT $3`, id, after, BatchSize)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var list []event.Message
	for rows.Next() {
		var m event.Message
		var b []byte
		if err = rows.Scan(&m.Seq, &b); err != nil {
			return nil, err
		}
		m.Event = b
		list = append(list, m)
	}
	return list, rows.Err()
}
