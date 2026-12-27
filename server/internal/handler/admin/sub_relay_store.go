package admin

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/go-sql-driver/mysql"
)

// newSubRelaySQLStore 用已有连接池构造 SubRelayStore。
func newSubRelaySQLStore(db *sql.DB) SubRelayStore {
	return &subRelaySQLStore{db: db}
}

type subRelaySQLStore struct {
	db *sql.DB
}

const subRelaySelectColumns = `id, addr, mode, cert_mode, port, tunnel_connect_host, tunnel_connect_port, ` +
	`tunnel_origin_host, note, status, config_version, install_token, ` +
	`last_check_at, last_heartbeat_at, last_error, created_at, updated_at`

func scanSubRelayRow(row interface{ Scan(...any) error }) (*SubRelay, error) {
	var (
		r           SubRelay
		connectHost sql.NullString
		connectPort sql.NullInt64
		originHost  sql.NullString
		note        sql.NullString
		cfgVer      sql.NullString
		token       sql.NullString
		lastErr     sql.NullString
		lastCheck   sql.NullTime
		lastBeat    sql.NullTime
		createdAt   sql.NullTime
		updatedAt   sql.NullTime
	)
	if err := row.Scan(&r.ID, &r.Addr, &r.Mode, &r.CertMode, &r.Port,
		&connectHost, &connectPort, &originHost, &note, &r.Status,
		&cfgVer, &token, &lastCheck, &lastBeat, &lastErr, &createdAt, &updatedAt); err != nil {
		return nil, err
	}
	r.CertMode = subRelayEffectiveCertMode(r.CertMode)
	r.TunnelConnectHost = connectHost.String
	if connectPort.Valid && connectPort.Int64 > 0 && connectPort.Int64 <= 65535 {
		r.TunnelConnectPort = int(connectPort.Int64)
	}
	r.TunnelOriginHost = originHost.String
	r.Note = note.String
	r.ConfigVersion = cfgVer.String
	r.InstallToken = token.String
	r.LastError = lastErr.String
	r.LastCheckAt = nullTimePtr(lastCheck)
	r.LastHeartbeatAt = nullTimePtr(lastBeat)
	r.CreatedAt = nullTimePtr(createdAt)
	r.UpdatedAt = nullTimePtr(updatedAt)
	return &r, nil
}

func (s *subRelaySQLStore) List(ctx context.Context) ([]SubRelay, error) {
	rows, err := s.db.QueryContext(ctx,
		"SELECT "+subRelaySelectColumns+" FROM sub_relays ORDER BY id ASC")
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []SubRelay
	for rows.Next() {
		row, err := scanSubRelayRow(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *row)
	}
	return out, rows.Err()
}

func (s *subRelaySQLStore) Get(ctx context.Context, id int64) (*SubRelay, error) {
	return scanSubRelayRow(s.db.QueryRowContext(ctx,
		"SELECT "+subRelaySelectColumns+" FROM sub_relays WHERE id = ?", id))
}

func (s *subRelaySQLStore) GetByToken(ctx context.Context, token string) (*SubRelay, error) {
	return scanSubRelayRow(s.db.QueryRowContext(ctx,
		"SELECT "+subRelaySelectColumns+" FROM sub_relays WHERE install_token = ? LIMIT 1", token))
}

func (s *subRelaySQLStore) Create(ctx context.Context, row SubRelay, now time.Time) (int64, error) {
	status := row.Status
	if status == "" {
		status = subRelayStatusNew
	}
	certMode := subRelayEffectiveCertMode(row.CertMode)
	res, err := s.db.ExecContext(ctx,
		"INSERT INTO sub_relays (addr, mode, cert_mode, port, tunnel_connect_host, tunnel_connect_port, tunnel_origin_host, note, status, config_version, install_token, created_at, updated_at) "+
			"VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)",
		row.Addr, row.Mode, certMode, row.Port,
		subRelayNullString(row.TunnelConnectHost), subRelayNullPort(row.TunnelConnectPort),
		subRelayNullString(row.TunnelOriginHost), subRelayNullString(row.Note), status,
		subRelayNullString(row.ConfigVersion), subRelayNullString(row.InstallToken),
		now.UTC().Truncate(time.Second), now.UTC().Truncate(time.Second))
	if err != nil {
		// 表上 addr 有唯一索引：并发下先查再插也会漏，最终以 1062 为准。
		if subRelayDuplicateKey(err) {
			return 0, errSubRelayAddrExists
		}
		return 0, err
	}
	return res.LastInsertId()
}

func (s *subRelaySQLStore) Update(ctx context.Context, row SubRelay, now time.Time) error {
	ts := now.UTC().Truncate(time.Second)
	_, err := s.db.ExecContext(ctx,
		"UPDATE sub_relays SET addr = ?, mode = ?, cert_mode = ?, port = ?, "+
			"tunnel_connect_host = ?, tunnel_connect_port = ?, tunnel_origin_host = ?, note = ?, "+
			"status = ?, config_version = NULL, last_error = NULL, last_check_at = NULL, last_heartbeat_at = NULL, "+
			"updated_at = ? WHERE id = ?",
		row.Addr, row.Mode, subRelayEffectiveCertMode(row.CertMode), row.Port,
		subRelayNullString(row.TunnelConnectHost), subRelayNullPort(row.TunnelConnectPort),
		subRelayNullString(row.TunnelOriginHost), subRelayNullString(row.Note),
		subRelayStatusNew, ts, row.ID)
	if err != nil {
		if subRelayDuplicateKey(err) {
			return errSubRelayAddrExists
		}
		return err
	}
	return nil
}

func (s *subRelaySQLStore) UpdateInstallToken(ctx context.Context, id int64, token string, now time.Time) error {
	_, err := s.db.ExecContext(ctx,
		"UPDATE sub_relays SET install_token = ?, updated_at = ? WHERE id = ?",
		token, now.UTC().Truncate(time.Second), id)
	return err
}

func (s *subRelaySQLStore) UpdateProbe(ctx context.Context, id int64, status, configVersion, lastError string, checkedAt time.Time) error {
	check := checkedAt.UTC().Truncate(time.Second)
	_, err := s.db.ExecContext(ctx,
		"UPDATE sub_relays SET status = ?, config_version = ?, last_error = ?, last_check_at = ?, updated_at = ? WHERE id = ?",
		status, subRelayNullString(configVersion), subRelayNullString(lastError), check, check, id)
	return err
}

func (s *subRelaySQLStore) RecordHeartbeat(ctx context.Context, addr, configVersion string, heartbeatAt time.Time) error {
	beat := heartbeatAt.UTC().Truncate(time.Second)
	cutoff := beat.Add(-subRelayHeartbeatThrottle)
	_, err := s.db.ExecContext(ctx,
		"UPDATE sub_relays SET status = ?, config_version = ?, last_error = NULL, "+
			"last_check_at = ?, last_heartbeat_at = ?, updated_at = ? "+
			"WHERE mode = ? AND LOWER(TRIM(TRAILING '.' FROM addr)) = ? "+
			"AND (last_heartbeat_at IS NULL OR last_heartbeat_at <= ? OR status <> ? "+
			"OR config_version IS NULL OR config_version <> ?)",
		subRelayStatusOnline, configVersion, beat, beat, beat,
		subRelayModeTunnel, addr, cutoff, subRelayStatusOnline, configVersion)
	return err
}

func (s *subRelaySQLStore) Delete(ctx context.Context, id int64) error {
	_, err := s.db.ExecContext(ctx, "DELETE FROM sub_relays WHERE id = ?", id)
	return err
}

// subRelayNullString 空串写 NULL（note/config_version/install_token/last_error 都可空）。
func subRelayNullString(v string) any {
	if v == "" {
		return nil
	}
	return v
}

func subRelayNullPort(port int) any {
	if port < 1 || port > 65535 {
		return nil
	}
	return port
}

// subRelayDuplicateKey 判定 MySQL 唯一键冲突（error 1062）。
func subRelayDuplicateKey(err error) bool {
	var me *mysql.MySQLError
	return errors.As(err, &me) && me.Number == 1062
}
