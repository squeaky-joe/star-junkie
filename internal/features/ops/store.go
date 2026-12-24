package ops

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

type querier interface {
	QueryContext(ctx context.Context, q string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, q string, args ...any) *sql.Row
	ExecContext(ctx context.Context, q string, args ...any) (sql.Result, error)
}

var (
	errNoOp      = errors.New("no such op")
	errTooMany   = fmt.Errorf("an op can have at most %d ships", MaxShips)
	errNoSuchNum = errors.New("there's no ship with that number")
)

// loadOp reads an op with its ships and seats. The DB has one connection: pass the open tx
// when inside one, never d.DB.
func loadOp(ctx context.Context, q querier, guildID string, id int64) (Op, error) {
	var o Op
	err := q.QueryRowContext(ctx, `SELECT id, guild_id, channel_id, message_id, title, start_unix, creator_id, status FROM ops WHERE id = ? AND guild_id = ?`, id, guildID).
		Scan(&o.ID, &o.GuildID, &o.ChannelID, &o.MessageID, &o.Title, &o.Start, &o.Creator, &o.Status)
	if errors.Is(err, sql.ErrNoRows) {
		return o, errNoOp
	}
	if err != nil {
		return o, err
	}
	rows, err := q.QueryContext(ctx, `SELECT id, name FROM ops_ships WHERE ops_id = ? ORDER BY position, id`, id)
	if err != nil {
		return o, err
	}
	for rows.Next() {
		var sh Ship
		if err := rows.Scan(&sh.ID, &sh.Name); err != nil {
			rows.Close()
			return o, err
		}
		o.Ships = append(o.Ships, sh)
	}
	rows.Close()
	srows, err := q.QueryContext(ctx, `SELECT id, ship_id, role, position, user_id FROM ops_seats WHERE ops_id = ? ORDER BY ship_id, position, id`, id)
	if err != nil {
		return o, err
	}
	defer srows.Close()
	for srows.Next() {
		var se Seat
		if err := srows.Scan(&se.ID, &se.ShipID, &se.Role, &se.Pos, &se.UserID); err != nil {
			return o, err
		}
		for k := range o.Ships {
			if o.Ships[k].ID == se.ShipID {
				o.Ships[k].Seats = append(o.Ships[k].Seats, se)
			}
		}
	}
	return o, srows.Err()
}

func getOp(ctx context.Context, db *sql.DB, guildID string, id int64) (Op, error) {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return Op{}, err
	}
	defer tx.Rollback()
	return loadOp(ctx, tx, guildID, id)
}

func createOp(ctx context.Context, db *sql.DB, o Op) (int64, error) {
	res, err := db.ExecContext(ctx, `INSERT INTO ops (guild_id, channel_id, title, start_unix, creator_id, created_at) VALUES (?, ?, ?, ?, ?, ?)`,
		o.GuildID, o.ChannelID, o.Title, o.Start, o.Creator, time.Now().Unix())
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

func deleteOp(ctx context.Context, db *sql.DB, id int64) {
	_, _ = db.ExecContext(ctx, `DELETE FROM ops WHERE id = ?`, id)
}

func setMessage(ctx context.Context, db *sql.DB, id int64, channelID, messageID string) error {
	_, err := db.ExecContext(ctx, `UPDATE ops SET channel_id = ?, message_id = ? WHERE id = ?`, channelID, messageID, id)
	return err
}

func setStatus(ctx context.Context, db *sql.DB, guildID string, id int64, status string) error {
	res, err := db.ExecContext(ctx, `UPDATE ops SET status = ? WHERE id = ? AND guild_id = ?`, status, id, guildID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return errNoOp
	}
	return nil
}

// addShip adds a ship and its seats in one transaction and returns the updated op.
func addShip(ctx context.Context, db *sql.DB, guildID string, opID int64, name string, specs []SeatSpec) (Op, error) {
	if _, err := validateSpecs(specs); err != nil {
		return Op{}, err
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return Op{}, err
	}
	defer tx.Rollback()
	o, err := loadOp(ctx, tx, guildID, opID)
	if err != nil {
		return o, err
	}
	if o.Status != StatusOpen {
		return o, errNotOpen
	}
	if len(o.Ships) >= MaxShips {
		return o, errTooMany
	}
	res, err := tx.ExecContext(ctx, `INSERT INTO ops_ships (ops_id, name, position) VALUES (?, ?, ?)`, opID, strings.TrimSpace(name), len(o.Ships)+1)
	if err != nil {
		return o, err
	}
	shipID, _ := res.LastInsertId()
	pos := 0
	for _, sp := range specs {
		for range sp.Count {
			pos++
			if _, err := tx.ExecContext(ctx, `INSERT INTO ops_seats (ops_id, ship_id, role, position) VALUES (?, ?, ?, ?)`, opID, shipID, sp.Role, pos); err != nil {
				return o, err
			}
		}
	}
	if err := tx.Commit(); err != nil {
		return o, err
	}
	return getOp(ctx, db, guildID, opID)
}

// removeShip removes ship number n (1-based, as shown in the post) and its seats.
func removeShip(ctx context.Context, db *sql.DB, guildID string, opID int64, n int) (Op, error) {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return Op{}, err
	}
	defer tx.Rollback()
	o, err := loadOp(ctx, tx, guildID, opID)
	if err != nil {
		return o, err
	}
	if o.Status != StatusOpen {
		return o, errNotOpen
	}
	if n < 1 || n > len(o.Ships) {
		return o, errNoSuchNum
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM ops_ships WHERE id = ?`, o.Ships[n-1].ID); err != nil { // seats cascade
		return o, err
	}
	for k, sh := range o.Ships[n:] {
		if _, err := tx.ExecContext(ctx, `UPDATE ops_ships SET position = ? WHERE id = ?`, n+k, sh.ID); err != nil {
			return o, err
		}
	}
	if err := tx.Commit(); err != nil {
		return o, err
	}
	return getOp(ctx, db, guildID, opID)
}

// claimSeat applies planClaim atomically. SQLite serialises writers (and the pool has one connection),
// and the unique index backs it up, so a seat can't be double-claimed.
func claimSeat(ctx context.Context, db *sql.DB, guildID string, opID, seatID int64, uid string) (Op, error) {
	return mutateSeats(ctx, db, guildID, opID, uid, func(o Op) (int64, int64, error) { return planClaim(o, seatID, uid) })
}

func leaveSeat(ctx context.Context, db *sql.DB, guildID string, opID int64, uid string) (Op, error) {
	return mutateSeats(ctx, db, guildID, opID, uid, func(o Op) (int64, int64, error) {
		id, err := planLeave(o, uid)
		return id, 0, err
	})
}

func mutateSeats(ctx context.Context, db *sql.DB, guildID string, opID int64, uid string, plan func(Op) (release, claim int64, err error)) (Op, error) {
	// Seats are only changed inside a write transaction that re-reads the op first.
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return Op{}, err
	}
	defer tx.Rollback()
	o, err := loadOp(ctx, tx, guildID, opID)
	if err != nil {
		return o, err
	}
	release, claim, err := plan(o)
	if err != nil {
		return o, err
	}
	if release != 0 {
		if _, err := tx.ExecContext(ctx, `UPDATE ops_seats SET user_id = '' WHERE id = ?`, release); err != nil {
			return o, err
		}
	}
	if claim != 0 {
		// The `user_id = ''` guard makes the claim itself atomic.
		res, err := tx.ExecContext(ctx, `UPDATE ops_seats SET user_id = ? WHERE id = ? AND user_id = ''`, uid, claim)
		if err != nil {
			return o, err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return o, errTaken
		}
	}
	if err := tx.Commit(); err != nil {
		return o, err
	}
	return getOp(ctx, db, guildID, opID)
}

// listOps returns the guild's ops that are still open (for autocomplete), newest first.
func listOps(ctx context.Context, db *sql.DB, guildID, query string, limit int) ([]Op, error) {
	rows, err := db.QueryContext(ctx, `SELECT id, title FROM ops WHERE guild_id = ? AND status = 'open' AND (title LIKE ? ESCAPE '\' OR CAST(id AS TEXT) = ?) ORDER BY id DESC LIMIT ?`,
		guildID, "%"+escapeLike(query)+"%", strings.TrimPrefix(strings.TrimSpace(query), "#"), limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Op
	for rows.Next() {
		var o Op
		if err := rows.Scan(&o.ID, &o.Title); err != nil {
			return nil, err
		}
		out = append(out, o)
	}
	return out, rows.Err()
}

func escapeLike(s string) string {
	return strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(s)
}
