// Package auth 的 SCRAM 凭据模型与生成。
//
// 凭据以 SCRAM 格式存储：仅保存 salt、迭代次数、StoredKey 与 ServerKey，
// 不保存明文口令或 SaltedPassword/ClientKey。即便凭据存储被完整泄露，攻击者
// 也无法直接登录（仍需对每个口令做 PBKDF2 迭代做离线爆破，成本高昂）。
package auth

import (
	"encoding/base64"
	"fmt"
)

// Credential 是一个用户的 SCRAM-SHA-256 认证凭据（可安全持久化）。
type Credential struct {
	Mechanism  string `bson:"mechanism"`  // 认证机制，固定 "SCRAM-SHA-256"
	Iterations int    `bson:"iterations"` // PBKDF2 迭代次数
	Salt       string `bson:"salt"`       // base64 编码的盐
	StoredKey  string `bson:"storedKey"`  // base64 编码的 StoredKey = H(ClientKey)
	ServerKey  string `bson:"serverKey"`  // base64 编码的 ServerKey
}

// MechanismName 是本实现支持的唯一 SASL 机制名。
const MechanismName = "SCRAM-SHA-256"

// NewCredential 依据明文口令生成 SCRAM 凭据：
//   - 生成 CSPRNG 盐；
//   - PBKDF2 派生 SaltedPassword；
//   - 派生并存储 StoredKey / ServerKey。
//
// iterations<MinIterationCount 时提升到 DefaultIterationCount。
func NewCredential(password string, iterations int) (*Credential, error) {
	if iterations < MinIterationCount {
		iterations = DefaultIterationCount
	}
	salt, err := GenerateSalt(SaltLen)
	if err != nil {
		return nil, err
	}
	return newCredentialWithSalt(password, salt, iterations)
}

// newCredentialWithSalt 使用给定盐生成凭据（供测试以固定盐复现向量）。
func newCredentialWithSalt(password string, salt []byte, iterations int) (*Credential, error) {
	salted, err := SaltedPassword(normalizePassword(password), salt, iterations)
	if err != nil {
		return nil, err
	}
	_, storedKey, serverKey := DeriveKeys(salted)
	return &Credential{
		Mechanism:  MechanismName,
		Iterations: iterations,
		Salt:       base64.StdEncoding.EncodeToString(salt),
		StoredKey:  base64.StdEncoding.EncodeToString(storedKey),
		ServerKey:  base64.StdEncoding.EncodeToString(serverKey),
	}, nil
}

// decodeSalt 返回解码后的盐字节。
func (c *Credential) decodeSalt() ([]byte, error) {
	b, err := base64.StdEncoding.DecodeString(c.Salt)
	if err != nil {
		return nil, fmt.Errorf("凭据盐解码失败: %w", err)
	}
	return b, nil
}

// decodeStoredKey 返回解码后的 StoredKey 字节。
func (c *Credential) decodeStoredKey() ([]byte, error) {
	b, err := base64.StdEncoding.DecodeString(c.StoredKey)
	if err != nil {
		return nil, fmt.Errorf("StoredKey 解码失败: %w", err)
	}
	return b, nil
}

// decodeServerKey 返回解码后的 ServerKey 字节。
func (c *Credential) decodeServerKey() ([]byte, error) {
	b, err := base64.StdEncoding.DecodeString(c.ServerKey)
	if err != nil {
		return nil, fmt.Errorf("ServerKey 解码失败: %w", err)
	}
	return b, nil
}

// Validate 校验凭据字段的完整性与合法性。
func (c *Credential) Validate() error {
	if c.Mechanism != MechanismName {
		return fmt.Errorf("不支持的认证机制: %s", c.Mechanism)
	}
	if c.Iterations < MinIterationCount {
		return fmt.Errorf("迭代次数 %d 低于安全下限 %d", c.Iterations, MinIterationCount)
	}
	if _, err := c.decodeSalt(); err != nil {
		return err
	}
	if _, err := c.decodeStoredKey(); err != nil {
		return err
	}
	if _, err := c.decodeServerKey(); err != nil {
		return err
	}
	return nil
}
