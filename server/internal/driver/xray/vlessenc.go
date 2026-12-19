package xray

import (
	"crypto/mlkem"
	"crypto/rand"
	"fmt"
	"strings"

	"golang.org/x/crypto/curve25519"
)

// VLESS Encryption 的 auth 模式与 `xray vlessenc` 输出保持一致：
//   - X25519：32 字节私钥/公钥；
//   - ML-KEM-768：64 字节解封装种子 / 1184 字节封装公钥；
//   - 派生模式只改变前缀里的传输保护模式（native / xorpub / random），密钥材料不变。
const vlessEncPrefix = "mlkem768x25519plus"

// VlessEncAuth 是前端密钥生成下拉的一项。
type VlessEncAuth struct {
	ID         string `json:"id"`
	Label      string `json:"label"`
	Decryption string `json:"decryption"`
	Encryption string `json:"encryption"`
}

// GenerateVlessEncAuths 一次性生成 3x-ui 同款六组 VLESS Encryption 密钥：
// X25519 与 ML-KEM-768 各带 native / xorpub / random 三种模式。
func GenerateVlessEncAuths() ([]VlessEncAuth, error) {
	x25519Dec, x25519Enc, err := generateX25519VlessEnc()
	if err != nil {
		return nil, err
	}
	mlkemDec, mlkemEnc, err := generateMLKEM768VlessEnc()
	if err != nil {
		return nil, err
	}

	out := make([]VlessEncAuth, 0, 6)
	out = append(out, vlessEncVariants("x25519", "X25519, not Post-Quantum", x25519Dec, x25519Enc)...)
	out = append(out, vlessEncVariants("mlkem768", "ML-KEM-768, Post-Quantum", mlkemDec, mlkemEnc)...)
	return out, nil
}

func vlessEncVariants(id, label, decryption, encryption string) []VlessEncAuth {
	return []VlessEncAuth{
		{
			ID:         id,
			Label:      label,
			Decryption: decryption,
			Encryption: encryption,
		},
		{
			ID:         id + "_xorpub",
			Label:      label + " (xorpub)",
			Decryption: strings.Replace(decryption, ".native.", ".xorpub.", 1),
			Encryption: strings.Replace(encryption, ".native.", ".xorpub.", 1),
		},
		{
			ID:         id + "_random",
			Label:      label + " (random)",
			Decryption: strings.Replace(decryption, ".native.", ".random.", 1),
			Encryption: strings.Replace(encryption, ".native.", ".random.", 1),
		},
	}
}

func generateX25519VlessEnc() (string, string, error) {
	var raw [32]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", "", fmt.Errorf("generate x25519 vless encryption key: %w", err)
	}
	sk := clampScalar(raw)
	pk, err := curve25519.X25519(sk[:], curve25519.Basepoint)
	if err != nil {
		return "", "", fmt.Errorf("derive x25519 vless encryption public key: %w", err)
	}
	decryption := vlessEncPrefix + ".native.600s." + Base64URL(sk[:])
	encryption := vlessEncPrefix + ".native.0rtt." + Base64URL(pk)
	return decryption, encryption, nil
}

func generateMLKEM768VlessEnc() (string, string, error) {
	seed := make([]byte, mlkem.SeedSize)
	if _, err := rand.Read(seed); err != nil {
		return "", "", fmt.Errorf("generate ml-kem-768 vless encryption seed: %w", err)
	}
	dk, err := mlkem.NewDecapsulationKey768(seed)
	if err != nil {
		return "", "", fmt.Errorf("derive ml-kem-768 decapsulation key: %w", err)
	}
	decryption := vlessEncPrefix + ".native.600s." + Base64URL(seed)
	encryption := vlessEncPrefix + ".native.0rtt." + Base64URL(dk.EncapsulationKey().Bytes())
	return decryption, encryption, nil
}
