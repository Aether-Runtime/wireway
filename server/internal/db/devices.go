package db

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
)

type Device struct {
	Action   string
	Account  string
	Scope    string
	Identity string
}

type Authorization struct {
	Status   string `json:"status,omitempty"`
	Identity string `json:"identity,omitempty"`
	Token    string `json:"token,omitempty"`
}

func (d *DB) StartDevice(ctx context.Context, secret, code, action, account string) error {
	_, err := d.Exec(ctx, "INSERT INTO devices(hash,code,action,account) VALUES($1,$2,$3,$4)", Hash(secret), code, action, account)
	return err
}

func (d *DB) ActivateDevice(ctx context.Context, code, state string) (string, error) {
	var action string
	err := d.QueryRow(ctx, `UPDATE devices SET state=$1,code=NULL
        WHERE code=$2 AND expires>now() RETURNING action`, state, code).Scan(&action)
	return action, err
}

func (d *DB) SetInstallation(ctx context.Context, state, installation string) bool {
	result, err := d.Exec(ctx, `UPDATE devices SET installation=$1
        WHERE state=$2 AND action='github' AND expires>now()`, installation, state)
	return err == nil && result.RowsAffected() == 1
}

func (d *DB) PendingDevice(ctx context.Context, state string) (Device, error) {
	var device Device
	err := d.QueryRow(ctx, `SELECT action,account,coalesce(installation,'') FROM devices
        WHERE state=$1 AND expires>now() AND identity IS NULL`, state).
		Scan(&device.Action, &device.Account, &device.Scope)
	return device, err
}

func (d *DB) ApproveDevice(ctx context.Context, state string, device Device) error {
	return pgx.BeginFunc(ctx, d.Pool, func(tx pgx.Tx) error {
		result, err := tx.Exec(ctx, `UPDATE devices SET account=$1,identity=$2,state=NULL
            WHERE state=$3 AND expires>now()`, device.Account, device.Identity, state)
		if err != nil {
			return err
		}
		if result.RowsAffected() != 1 {
			return errors.New("expired authorization")
		}
		if device.Action == "login" {
			_, err = tx.Exec(ctx, "INSERT INTO accounts(id) VALUES($1) ON CONFLICT DO NOTHING", device.Account)
			return err
		}
		_, err = tx.Exec(ctx, `INSERT INTO links(account,source,scope,identity) VALUES($1,$2,$3,$4)
            ON CONFLICT(account,source,scope) DO UPDATE SET identity=excluded.identity`,
			device.Account, device.Action, device.Scope, device.Identity)
		return err
	})
}

func (d *DB) RedeemDevice(ctx context.Context, secret string) (Authorization, error) {
	tx, err := d.Begin(ctx)
	if err != nil {
		return Authorization{}, err
	}
	defer tx.Rollback(ctx)
	hash := Hash(secret)
	var device Device
	err = tx.QueryRow(ctx, `SELECT coalesce(identity,''),action,account FROM devices
        WHERE hash=$1 AND expires>now() FOR UPDATE`, hash).
		Scan(&device.Identity, &device.Action, &device.Account)
	if err != nil {
		return Authorization{}, err
	}
	if device.Identity == "" {
		return Authorization{Status: "pending"}, nil
	}
	auth := Authorization{Identity: device.Identity}
	if device.Action == "login" {
		auth.Token = Secret() + Secret()
		_, err = tx.Exec(ctx, "INSERT INTO tokens(hash,account) VALUES($1,$2)", Hash(auth.Token), device.Account)
		if err != nil {
			return Authorization{}, err
		}
	}
	if _, err = tx.Exec(ctx, "DELETE FROM devices WHERE hash=$1", hash); err != nil {
		return Authorization{}, err
	}
	return auth, tx.Commit(ctx)
}
