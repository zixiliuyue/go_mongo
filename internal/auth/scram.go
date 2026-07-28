// Package auth 实现基于 SCRAM-SHA-256 的认证与用户凭据管理。
//
// SCRAM（Salted Challenge Response Authentication Mechanism）是 RFC 5802 定义的
// 通用挑战-响应认证框架，SHA-256 变体由 RFC 7677 规定。相较明文口令，SCRAM 的
// 核心优势在于：
//   - 服务端只存储 salt、迭代次数与 StoredKey/ServerKey，绝不存明文口令或可直接
//     用于登录的等价物（抵御数据库泄露后的离线复用）；
//   - 通过随机 nonce 与 PBKDF2 迭代加盐，抵御重放攻击与离线字典/彩虹表攻击；
//   - 通过 ServerSignature 实现服务端到客户端的“互相认证”，抵御中间人伪造服务端。
//
// 本文件实现 SCRAM 的密码学原语（RFC 5802 §3）与线路消息的构造/解析（§5、§7）。
// 所有随机数均来自 crypto/rand（CSPRNG）；哈希与 PBKDF2 使用标准库实现。
package auth

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"fmt"
	"strconv"
	"strings"

	"crypto/pbkdf2"
)

const (
	// SaltLen 是生成盐的字节长度。RFC 未强制，安全实践要求 ≥16 字节。
	SaltLen = 16
	// NonceLen 是随机 nonce 的字节长度（编码前）。足够长以防重放与碰撞。
	NonceLen = 24
	// DefaultIterationCount 是 PBKDF2 默认迭代次数。RFC 7677 要求 ≥4096。
	DefaultIterationCount = 15000
	// MinIterationCount 是允许的最小迭代次数（安全下限，RFC 7677 §4）。
	MinIterationCount = 4096
	// keyLen 是派生密钥长度，等于 SHA-256 输出（32 字节）。
	keyLen = sha256.Size
)

// b64 是 SCRAM 线路编码使用的标准 base64（带填充），见 RFC 5802 §5.1。
var b64 = base64.StdEncoding

// GenerateSalt 使用 CSPRNG 生成 n 字节的随机盐；n<SaltLen 时提升到 SaltLen。
func GenerateSalt(n int) ([]byte, error) {
	if n < SaltLen {
		n = SaltLen
	}
	salt := make([]byte, n)
	if _, err := rand.Read(salt); err != nil {
		return nil, fmt.Errorf("生成随机盐失败: %w", err)
	}
	return salt, nil
}

// generateNonce 生成 base64 编码的随机 nonce（用于 client/server nonce）。
func generateNonce() (string, error) {
	raw := make([]byte, NonceLen)
	if _, err := rand.Read(raw); err != nil {
		return "", fmt.Errorf("生成 nonce 失败: %w", err)
	}
	return b64.EncodeToString(raw), nil
}

// SaltedPassword 计算 SaltedPassword = PBKDF2(HMAC-SHA-256, password, salt, i)。
// 对应 RFC 5802 §3。password 应为已规范化（SASLprep）的口令，见 normalizePassword。
func SaltedPassword(password string, salt []byte, iterations int) ([]byte, error) {
	if iterations < MinIterationCount {
		return nil, fmt.Errorf("迭代次数 %d 低于安全下限 %d", iterations, MinIterationCount)
	}
	// crypto/pbkdf2（Go 1.24 标准库）内部使用 HMAC-SHA-256 作为 PRF。
	key, err := pbkdf2.Key(sha256.New, password, salt, iterations, keyLen)
	if err != nil {
		return nil, fmt.Errorf("PBKDF2 派生失败: %w", err)
	}
	return key, nil
}

// hmacSum 计算 HMAC-SHA-256(key, data)。
func hmacSum(key, data []byte) []byte {
	mac := hmac.New(sha256.New, key)
	mac.Write(data)
	return mac.Sum(nil)
}

// sha256Sum 计算 SHA-256(data)。
func sha256Sum(data []byte) []byte {
	sum := sha256.Sum256(data)
	return sum[:]
}

// xorBytes 返回 a、b 的逐字节异或结果，要求长度相等。
func xorBytes(a, b []byte) []byte {
	out := make([]byte, len(a))
	for i := range a {
		out[i] = a[i] ^ b[i]
	}
	return out
}

// DeriveKeys 从 SaltedPassword 派生 SCRAM 三把密钥（RFC 5802 §3）：
//   - ClientKey = HMAC(SaltedPassword, "Client Key")
//   - StoredKey = H(ClientKey)
//   - ServerKey = HMAC(SaltedPassword, "Server Key")
//
// 服务端只持久化 StoredKey 与 ServerKey；ClientKey 不落盘。
func DeriveKeys(saltedPassword []byte) (clientKey, storedKey, serverKey []byte) {
	clientKey = hmacSum(saltedPassword, []byte("Client Key"))
	storedKey = sha256Sum(clientKey)
	serverKey = hmacSum(saltedPassword, []byte("Server Key"))
	return clientKey, storedKey, serverKey
}

// authMessage 拼接 SCRAM 的 AuthMessage（RFC 5802 §3）：
// client-first-bare + "," + server-first + "," + client-final-without-proof。
func authMessage(clientFirstBare, serverFirst, clientFinalWithoutProof string) []byte {
	return []byte(clientFirstBare + "," + serverFirst + "," + clientFinalWithoutProof)
}

// computeClientProof 计算 ClientProof = ClientKey XOR HMAC(StoredKey, AuthMessage)。
func computeClientProof(clientKey, storedKey, authMsg []byte) []byte {
	clientSignature := hmacSum(storedKey, authMsg)
	return xorBytes(clientKey, clientSignature)
}

// computeServerSignature 计算 ServerSignature = HMAC(ServerKey, AuthMessage)。
func computeServerSignature(serverKey, authMsg []byte) []byte {
	return hmacSum(serverKey, authMsg)
}

// recoverStoredKey 从客户端证明反推 StoredKey，用于服务端校验：
// ClientKey = ClientProof XOR ClientSignature；StoredKey' = H(ClientKey)。
// 校验通过当且仅当 StoredKey' == 存储的 StoredKey。
func recoverStoredKey(clientProof, storedKey, authMsg []byte) []byte {
	clientSignature := hmacSum(storedKey, authMsg)
	clientKey := xorBytes(clientProof, clientSignature)
	return sha256Sum(clientKey)
}

// constantTimeEqual 以恒定时间比较两个字节切片，防止时序侧信道。
func constantTimeEqual(a, b []byte) bool {
	return subtle.ConstantTimeCompare(a, b) == 1
}

// ---- 线路消息的解析与构造（RFC 5802 §7 ABNF 的实用子集）----

// clientFirst 表示解析后的 client-first-message。
type clientFirst struct {
	gs2Header string // GS2 头，如 "n,,"（无 channel binding）或 "y,," / "p=tls-server-end-point,,"
	bare      string // client-first-message-bare，即去掉 GS2 头后的部分
	username  string // 认证用户名（SCRAM 属性 n，已做 =2C/=3D 反转义）
	nonce     string // 客户端 nonce（SCRAM 属性 r）
}

// parseClientFirst 解析 client-first-message：
//
//	gs2-header , "n=" saslname , "r=" c-nonce
//
// gs2-header = gs2-cbind-flag "," [ authzid ] ","
// 其中 gs2-cbind-flag ∈ { "n", "y", "p=<name>" }。
func parseClientFirst(msg string) (*clientFirst, error) {
	// 提取 GS2 头：形如 "<flag>,<authzid>,"，即前两个逗号之前的内容（含第二个逗号）。
	flag, rest, err := splitGS2Flag(msg)
	if err != nil {
		return nil, err
	}
	// rest 现在从 authzid 开始，需再切一个逗号得到 authzid 与 bare。
	comma := strings.IndexByte(rest, ',')
	if comma < 0 {
		return nil, fmt.Errorf("client-first 缺少 GS2 头结尾逗号")
	}
	authzid := rest[:comma]
	bare := rest[comma+1:]
	gs2Header := flag + "," + authzid + ","

	cf := &clientFirst{gs2Header: gs2Header, bare: bare}
	attrs, err := parseAttributes(bare)
	if err != nil {
		return nil, err
	}
	rawName, ok := attrs["n"]
	if !ok {
		return nil, fmt.Errorf("client-first 缺少用户名属性 n")
	}
	cf.username = decodeSaslName(rawName)
	cf.nonce, ok = attrs["r"]
	if !ok || cf.nonce == "" {
		return nil, fmt.Errorf("client-first 缺少 nonce 属性 r")
	}
	return cf, nil
}

// splitGS2Flag 解析并校验 GS2 cbind-flag，返回 flag 与其后的剩余串（authzid 起）。
func splitGS2Flag(msg string) (flag, rest string, err error) {
	switch {
	case strings.HasPrefix(msg, "n,"):
		return "n", msg[2:], nil
	case strings.HasPrefix(msg, "y,"):
		return "y", msg[2:], nil
	case strings.HasPrefix(msg, "p="):
		// p=<cb-name>,  —— 客户端要求 channel binding。
		comma := strings.IndexByte(msg, ',')
		if comma < 0 {
			return "", "", fmt.Errorf("GS2 头 channel-binding 标志格式非法")
		}
		return msg[:comma], msg[comma+1:], nil
	default:
		return "", "", fmt.Errorf("非法的 GS2 cbind-flag")
	}
}

// clientFinal 表示解析后的 client-final-message。
type clientFinal struct {
	channelBinding string // c= 属性（base64(GS2 头 + cbind data)）
	nonce          string // r= 属性（client+server nonce）
	proof          []byte // p= 属性（ClientProof，已 base64 解码）
	withoutProof   string // client-final-message-without-proof，用于重算 AuthMessage
}

// parseClientFinal 解析 client-final-message：
//
//	"c=" cbind , "r=" nonce , "p=" proof
func parseClientFinal(msg string) (*clientFinal, error) {
	// 分离 proof：proof 一定是最后一个属性。
	idx := strings.Index(msg, ",p=")
	if idx < 0 {
		return nil, fmt.Errorf("client-final 缺少 proof 属性 p")
	}
	withoutProof := msg[:idx]
	proofB64 := msg[idx+3:]

	attrs, err := parseAttributes(withoutProof)
	if err != nil {
		return nil, err
	}
	cf := &clientFinal{withoutProof: withoutProof}
	var ok bool
	if cf.channelBinding, ok = attrs["c"]; !ok {
		return nil, fmt.Errorf("client-final 缺少 channel-binding 属性 c")
	}
	if cf.nonce, ok = attrs["r"]; !ok {
		return nil, fmt.Errorf("client-final 缺少 nonce 属性 r")
	}
	proof, derr := b64.DecodeString(proofB64)
	if derr != nil {
		return nil, fmt.Errorf("client-final 的 proof 解码失败: %w", derr)
	}
	cf.proof = proof
	return cf, nil
}

// parseAttributes 解析逗号分隔的 SCRAM 属性列表 "k=v,k2=v2"，返回 map。
// 属性值本身可能含 '='（如 base64），因此按首个 '=' 切分。
func parseAttributes(s string) (map[string]string, error) {
	out := make(map[string]string)
	for _, part := range strings.Split(s, ",") {
		if part == "" {
			continue
		}
		eq := strings.IndexByte(part, '=')
		if eq < 1 {
			return nil, fmt.Errorf("非法的 SCRAM 属性片段: %q", part)
		}
		key := part[:eq]
		out[key] = part[eq+1:]
	}
	return out, nil
}

// buildServerFirst 构造 server-first-message：
//
//	"r=" combined-nonce , "s=" base64(salt) , "i=" iterations
func buildServerFirst(combinedNonce string, salt []byte, iterations int) string {
	return fmt.Sprintf("r=%s,s=%s,i=%d", combinedNonce, b64.EncodeToString(salt), iterations)
}

// buildServerFinal 构造 server-final-message：成功时为 "v=" base64(ServerSignature)。
func buildServerFinal(serverSignature []byte) string {
	return "v=" + b64.EncodeToString(serverSignature)
}

// decodeSaslName 反转义 SCRAM 用户名中的 =2C(',') 与 =3D('=')（RFC 5802 §5.1）。
func decodeSaslName(name string) string {
	name = strings.ReplaceAll(name, "=2C", ",")
	name = strings.ReplaceAll(name, "=3D", "=")
	return name
}

// encodeSaslName 转义用户名中的 ',' 与 '='，用于构造 SCRAM 消息。
func encodeSaslName(name string) string {
	name = strings.ReplaceAll(name, "=", "=3D")
	name = strings.ReplaceAll(name, ",", "=2C")
	return name
}

// parseIterations 解析迭代次数字符串并校验下限。
func parseIterations(s string) (int, error) {
	n, err := strconv.Atoi(s)
	if err != nil {
		return 0, fmt.Errorf("非法的迭代次数: %q", s)
	}
	if n < MinIterationCount {
		return 0, fmt.Errorf("迭代次数 %d 低于安全下限 %d", n, MinIterationCount)
	}
	return n, nil
}
