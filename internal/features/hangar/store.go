package hangar

import (
	"context"
	"database/sql"
	"strings"
	"time"
)

// Row is one (user, ship) entry.
type Row struct {
	UserID   string
	Ship     string
	Quantity int
	Nickname string
}

// FleetLine is one ship's org-wide total.
type FleetLine struct {
	Ship   string
	Total  int
	Owners int
}

const maxQty = 99

// addShip adds qty to what the member already has (capped at maxQty) and returns the new quantity.
// A non-empty nickname replaces the old one.
func addShip(ctx context.Context, db *sql.DB, guildID, userID, ship string, qty int, nick string) (int, error) {
	if _, err := db.ExecContext(ctx, `INSERT INTO hangar_ships (guild_id, user_id, ship, quantity, nickname, updated_at) VALUES (?, ?, ?, MIN(?, ?), ?, ?)
		ON CONFLICT(guild_id, user_id, ship) DO UPDATE SET
			quantity = MIN(quantity + excluded.quantity, ?),
			nickname = CASE WHEN excluded.nickname <> '' THEN excluded.nickname ELSE nickname END,
			updated_at = excluded.updated_at`,
		guildID, userID, ship, qty, maxQty, nick, time.Now().Unix(), maxQty); err != nil {
		return 0, err
	}
	var n int
	err := db.QueryRowContext(ctx, `SELECT quantity FROM hangar_ships WHERE guild_id = ? AND user_id = ? AND ship = ?`, guildID, userID, ship).Scan(&n)
	return n, err
}

// removeShip takes qty off (qty <= 0 removes the whole entry). It returns the quantity left and whether the member owned the ship.
func removeShip(ctx context.Context, db *sql.DB, guildID, userID, ship string, qty int) (left int, had bool, err error) {
	var have int
	err = db.QueryRowContext(ctx, `SELECT quantity FROM hangar_ships WHERE guild_id = ? AND user_id = ? AND ship = ?`, guildID, userID, ship).Scan(&have)
	if err == sql.ErrNoRows {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, err
	}
	if qty <= 0 || qty >= have {
		_, err = db.ExecContext(ctx, `DELETE FROM hangar_ships WHERE guild_id = ? AND user_id = ? AND ship = ?`, guildID, userID, ship)
		return 0, true, err
	}
	_, err = db.ExecContext(ctx, `UPDATE hangar_ships SET quantity = quantity - ?, updated_at = ? WHERE guild_id = ? AND user_id = ? AND ship = ?`,
		qty, time.Now().Unix(), guildID, userID, ship)
	return have - qty, true, err
}

func userShips(ctx context.Context, db *sql.DB, guildID, userID string) ([]Row, error) {
	rows, err := db.QueryContext(ctx, `SELECT user_id, ship, quantity, nickname FROM hangar_ships WHERE guild_id = ? AND user_id = ? ORDER BY ship COLLATE NOCASE`, guildID, userID)
	return scanRows(rows, err)
}

// owners lists who owns a ship (case-insensitive name match), biggest holdings first.
func owners(ctx context.Context, db *sql.DB, guildID, ship string) ([]Row, error) {
	rows, err := db.QueryContext(ctx, `SELECT user_id, ship, quantity, nickname FROM hangar_ships WHERE guild_id = ? AND ship = ? COLLATE NOCASE ORDER BY quantity DESC, user_id`, guildID, strings.TrimSpace(ship))
	return scanRows(rows, err)
}

func scanRows(rows *sql.Rows, err error) ([]Row, error) {
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Row
	for rows.Next() {
		var r Row
		if err := rows.Scan(&r.UserID, &r.Ship, &r.Quantity, &r.Nickname); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func fleet(ctx context.Context, db *sql.DB, guildID string) ([]FleetLine, error) {
	rows, err := db.QueryContext(ctx, `SELECT ship, SUM(quantity), COUNT(*) FROM hangar_ships WHERE guild_id = ? GROUP BY ship ORDER BY SUM(quantity) DESC, ship COLLATE NOCASE`, guildID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []FleetLine
	for rows.Next() {
		var l FleetLine
		if err := rows.Scan(&l.Ship, &l.Total, &l.Owners); err != nil {
			return nil, err
		}
		out = append(out, l)
	}
	return out, rows.Err()
}
