package admin

// 旧版把 DNS-01 用的 Cloudflare API Token 以明文存在 site_configs.dns_cf_token，
// 所有 DNS-01 证书共用一份 —— 任何一台节点签发时都能拿到全站 DNS 权限。
//
// 升级时把这份 token 复制到各 DNS-01 证书行（APP_KEY 加密），然后删掉全局明文。
// 幂等：没有旧键时直接返回；已经有 dns_token_enc 的证书不覆盖。

import (
	"context"
	"database/sql"
	"strings"

	"controlhub-server/internal/crypto"
)

// legacyDNSCFTokenKey 是旧版 site_configs 里的全局 Cloudflare Token 键。
const legacyDNSCFTokenKey = "dns_cf_token"

// MigrateLegacyDNSCFToken 迁移旧全局 token，返回被回填的证书行数。
func MigrateLegacyDNSCFToken(ctx context.Context, db *sql.DB, appKey []byte) (int64, error) {
	if db == nil {
		return 0, nil
	}
	var value sql.NullString
	err := db.QueryRowContext(ctx,
		"SELECT value FROM site_configs WHERE `key` = ?", legacyDNSCFTokenKey).Scan(&value)
	if err == sql.ErrNoRows {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}

	token := strings.TrimSpace(value.String)
	if token == "" {
		// 空值没有迁移意义，删掉这行避免后续误读。
		_, err := db.ExecContext(ctx, "DELETE FROM site_configs WHERE `key` = ?", legacyDNSCFTokenKey)
		return 0, err
	}

	enc, err := crypto.EncryptString(token, appKey)
	if err != nil {
		return 0, err
	}
	res, err := db.ExecContext(ctx,
		"UPDATE xray_certificates SET dns_token_enc = ? "+
			"WHERE method = 'dns-01' AND (dns_token_enc IS NULL OR dns_token_enc = '')", enc)
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()

	// 迁移成功后才删全局明文。上面失败会提前返回，不会走到这里。
	if _, err := db.ExecContext(ctx, "DELETE FROM site_configs WHERE `key` = ?", legacyDNSCFTokenKey); err != nil {
		return n, err
	}
	return n, nil
}
