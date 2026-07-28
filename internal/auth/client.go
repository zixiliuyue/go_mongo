// Package auth 的客户端 SCRAM 实现。
//
// 提供 SCRAM-SHA-256 的客户端一侧，用于：
//   - 内嵌客户端 / 工具与本服务器完成认证；
//   - 集成测试中驱动完整的四步握手并验证服务端签名（互认）。
//
// 客户端持有明文口令，按 RFC 5802 计算 ClientProof，并在收到 server-final 后
// 用 ServerSignature 校验服务端身份，从而抵御中间人伪造服务端。
package auth

import (
	"fmt"
)

// Client 表示一次客户端 SCRAM 会话。非并发安全，一次认证一个实例。
type Client struct {
	username    string
	password    string
	clientNonce string

	clientFirstBare string
	serverSignature []byte // 期望的服务端签名，用于校验 server-final
	gs2Header       string
}

// NewClient 创建客户端会话。使用默认 GS2 头 "n,,"（不使用 channel binding）。
func NewClient(username, password string) *Client {
	return &Client{username: username, password: password, gs2Header: "n,,"}
}

// FirstMessage 生成 client-first-message（含 GS2 头）。
func (c *Client) FirstMessage() (string, error) {
	nonce, err := generateNonce()
	if err != nil {
		return "", err
	}
	c.clientNonce = nonce
	bare := fmt.Sprintf("n=%s,r=%s", encodeSaslName(c.username), nonce)
	c.clientFirstBare = bare
	return c.gs2Header + bare, nil
}

// FinalMessage 依据 server-first-message 计算 client-final-message。
//
// 步骤（RFC 5802 §3、§5）：
//  1. 解析 server-first 得到 combined-nonce、salt、iterations；
//  2. 校验 combined-nonce 以本地 client nonce 为前缀（抵御服务端篡改/重放）；
//  3. PBKDF2 派生 SaltedPassword，再派生 ClientKey/StoredKey/ServerKey；
//  4. 计算 AuthMessage 与 ClientProof，构造 client-final；
//  5. 预先计算期望的 ServerSignature，供 ValidateServerFinal 校验。
func (c *Client) FinalMessage(serverFirst string) (string, error) {
	attrs, err := parseAttributes(serverFirst)
	if err != nil {
		return "", err
	}
	combinedNonce, ok := attrs["r"]
	if !ok {
		return "", fmt.Errorf("server-first 缺少 nonce r")
	}
	// combined-nonce 必须以客户端 nonce 开头，否则拒绝（服务端不可信）。
	if len(combinedNonce) <= len(c.clientNonce) || combinedNonce[:len(c.clientNonce)] != c.clientNonce {
		return "", fmt.Errorf("server nonce 未以 client nonce 为前缀，可能遭篡改")
	}
	saltB64, ok := attrs["s"]
	if !ok {
		return "", fmt.Errorf("server-first 缺少 salt s")
	}
	salt, derr := b64.DecodeString(saltB64)
	if derr != nil {
		return "", fmt.Errorf("salt 解码失败: %w", derr)
	}
	iterStr, ok := attrs["i"]
	if !ok {
		return "", fmt.Errorf("server-first 缺少迭代次数 i")
	}
	iterations, ierr := parseIterations(iterStr)
	if ierr != nil {
		return "", ierr
	}

	salted, err := SaltedPassword(normalizePassword(c.password), salt, iterations)
	if err != nil {
		return "", err
	}
	clientKey, storedKey, serverKey := DeriveKeys(salted)

	// channel-binding：c= base64(gs2Header)。
	cbind := b64.EncodeToString([]byte(c.gs2Header))
	clientFinalWithoutProof := fmt.Sprintf("c=%s,r=%s", cbind, combinedNonce)

	authMsg := authMessage(c.clientFirstBare, serverFirst, clientFinalWithoutProof)
	proof := computeClientProof(clientKey, storedKey, authMsg)

	// 预算服务端签名以便随后互认校验。
	c.serverSignature = computeServerSignature(serverKey, authMsg)

	clientFinal := fmt.Sprintf("%s,p=%s", clientFinalWithoutProof, b64.EncodeToString(proof))
	return clientFinal, nil
}

// ValidateServerFinal 校验 server-final-message 中的 ServerSignature（互相认证）。
// 校验通过说明服务端确实持有正确的 ServerKey，从而确认服务端身份。
func (c *Client) ValidateServerFinal(serverFinal string) error {
	attrs, err := parseAttributes(serverFinal)
	if err != nil {
		return err
	}
	// 服务端可能返回错误：e=<error>。
	if e, ok := attrs["e"]; ok {
		return fmt.Errorf("服务端返回认证错误: %s", e)
	}
	vB64, ok := attrs["v"]
	if !ok {
		return fmt.Errorf("server-final 缺少签名 v")
	}
	sig, derr := b64.DecodeString(vB64)
	if derr != nil {
		return fmt.Errorf("服务端签名解码失败: %w", derr)
	}
	if !constantTimeEqual(sig, c.serverSignature) {
		return fmt.Errorf("服务端签名校验失败，服务端身份不可信")
	}
	return nil
}
