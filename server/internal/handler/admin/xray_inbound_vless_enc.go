package admin

import (
	"controlhub-server/internal/driver/xray"

	"github.com/gin-gonic/gin"
)

// vlessEncryptionGenerate 生成六组 VLESS Encryption 密钥（X25519 / ML-KEM-768
// × native / xorpub / random）。纯本地随机数，不依赖节点在线，也不需要升级 agent。
func (d *NodeDomain) vlessEncryptionGenerate(c *gin.Context) {
	if _, ok := d.loadXrayNode(c); !ok {
		return
	}
	auths, err := xray.GenerateVlessEncAuths()
	if err != nil {
		d.failServer(c, "生成 VLESS Encryption 密钥", err)
		return
	}
	d.success(c, vlessEncAuthsPayload(auths))
}

func vlessEncAuthsPayload(auths []xray.VlessEncAuth) *jsObj {
	items := make(jsArr, 0, len(auths))
	for _, auth := range auths {
		items = append(items, jo(
			"id", auth.ID,
			"label", auth.Label,
			"decryption", auth.Decryption,
			"encryption", auth.Encryption,
		))
	}
	return jo("auths", items)
}
