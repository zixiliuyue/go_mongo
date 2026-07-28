// Package auth 的服务端 SCRAM 会话状态机（conversation）。
//
// 一次 SCRAM 认证由两个来回构成（RFC 5802 §5）：
//
//	客户端 --- client-first  --> 服务端     (saslStart)
//	客户端 <-- server-first  --- 服务端     返回 salt/iterations/combined-nonce
//	客户端 --- client-final  --> 服务端     (saslContinue) 携带 ClientProof
//	客户端 <-- server-final  --- 服务端     返回 ServerSignature（互认）
//
// 会话状态机确保消息严格按序、nonce 一致、证明可验，并在任一步失败时进入终止态。
package auth

import (
	"errors"
	"fmt"
	"strings"
)

// convState 表示会话所处阶段。
type convState int

const (
	stateInitial   convState = iota // 未开始
	stateFirstDone                  // 已处理 client-first，等待 client-final
	stateDone                       // 认证成功完成
	stateFailed                     // 认证失败或协议违规，终止
)

// ErrAuthFailed 表示认证失败（口令不匹配等），对外统一错误避免信息泄露。
var ErrAuthFailed = errors.New("认证失败")

// Conversation 是单次认证会话的服务端状态机。非并发安全，一个连接一个实例。
type Conversation struct {
	state       convState
	cred        *Credential
	username    string
	clientNonce string
	serverNonce string
	combinedNon string // client + server nonce
	salt        []byte
	iterations  int
	gs2Header   string // client-first 的 GS2 头，用于校验 client-final 的 channel binding

	// clientFirstBare / serverFirst 缓存用于重算 AuthMessage。
	clientFirstBare string
	serverFirst     string

	// credLookup 根据用户名返回凭据；用户不存在时返回 (nil, false)。
	credLookup func(username string) (*Credential, bool)
}

// NewConversation 创建会话。credLookup 用于按用户名解析凭据（依赖倒置，便于测试）。
func NewConversation(credLookup func(username string) (*Credential, bool)) *Conversation {
	return &Conversation{state: stateInitial, credLookup: credLookup}
}

// Username 返回本次会话认证的用户名（在处理完 client-first 后可用）。
func (c *Conversation) Username() string { return c.username }

// Done 报告认证是否已成功完成。
func (c *Conversation) Done() bool { return c.state == stateDone }

// Step1 处理 client-first-message，返回 server-first-message。
//
// 安全要点：
//   - 用户不存在时，为抵御用户名枚举，仍返回一个结构合法的 server-first（使用
//     伪造但稳定的盐与迭代次数），把失败推迟到证明校验阶段统一以 ErrAuthFailed 返回；
//   - server nonce 由 CSPRNG 生成并附加在 client nonce 之后，抵御重放。
func (c *Conversation) Step1(clientFirstMsg string) (string, error) {
	if c.state != stateInitial {
		c.state = stateFailed
		return "", fmt.Errorf("SCRAM 状态错误：client-first 出现在非初始态")
	}

	cf, err := parseClientFirst(clientFirstMsg)
	if err != nil {
		c.state = stateFailed
		return "", err
	}

	serverNonce, err := generateNonce()
	if err != nil {
		c.state = stateFailed
		return "", err
	}

	c.username = cf.username
	c.clientNonce = cf.nonce
	c.serverNonce = serverNonce
	c.combinedNon = cf.nonce + serverNonce
	c.gs2Header = cf.gs2Header
	c.clientFirstBare = cf.bare

	// 解析凭据；不存在时使用伪凭据以保持响应结构一致（抗用户名枚举）。
	cred, ok := c.credLookup(cf.username)
	if ok {
		c.cred = cred
		salt, serr := cred.decodeSalt()
		if serr != nil {
			c.state = stateFailed
			return "", serr
		}
		c.salt = salt
		c.iterations = cred.Iterations
	} else {
		c.cred = nil
		c.salt = deriveFakeSalt(cf.username)
		c.iterations = DefaultIterationCount
	}

	c.serverFirst = buildServerFirst(c.combinedNon, c.salt, c.iterations)
	c.state = stateFirstDone
	return c.serverFirst, nil
}

// Step2 处理 client-final-message，成功时返回 server-final-message。
//
// 校验项：
//   - nonce 必须等于 combined-nonce（抵御重放/拼接攻击）；
//   - channel-binding（c=）必须等于 base64(gs2Header)（本实现不启用真实 CB）；
//   - ClientProof 反推出的 StoredKey 必须与存储的 StoredKey 恒定时间相等。
func (c *Conversation) Step2(clientFinalMsg string) (string, error) {
	if c.state != stateFirstDone {
		c.state = stateFailed
		return "", fmt.Errorf("SCRAM 状态错误：client-final 出现在非预期态")
	}

	fin, err := parseClientFinal(clientFinalMsg)
	if err != nil {
		c.state = stateFailed
		return "", err
	}

	// nonce 校验：必须与 server-first 中下发的 combined-nonce 完全一致。
	if !constantTimeEqual([]byte(fin.nonce), []byte(c.combinedNon)) {
		c.state = stateFailed
		return "", fmt.Errorf("nonce 不匹配，可能为重放攻击")
	}

	// channel-binding 校验：c= 应为 base64(gs2Header)。
	if err := c.verifyChannelBinding(fin.channelBinding); err != nil {
		c.state = stateFailed
		return "", err
	}

	authMsg := authMessage(c.clientFirstBare, c.serverFirst, fin.withoutProof)

	// 用户不存在：走完流程后统一返回认证失败（此前已用伪盐维持结构）。
	if c.cred == nil {
		c.state = stateFailed
		return "", ErrAuthFailed
	}

	storedKey, err := c.cred.decodeStoredKey()
	if err != nil {
		c.state = stateFailed
		return "", err
	}
	// 反推 StoredKey 并恒定时间比较。
	recovered := recoverStoredKey(fin.proof, storedKey, authMsg)
	if !constantTimeEqual(recovered, storedKey) {
		c.state = stateFailed
		return "", ErrAuthFailed
	}

	// 互认：用 ServerKey 生成 ServerSignature 供客户端验证服务端身份。
	serverKey, err := c.cred.decodeServerKey()
	if err != nil {
		c.state = stateFailed
		return "", err
	}
	serverSig := computeServerSignature(serverKey, authMsg)
	c.state = stateDone
	return buildServerFinal(serverSig), nil
}

// verifyChannelBinding 校验 client-final 的 c= 属性。
//
// 本实现使用 GS2 cbind-flag = "n"（客户端不支持/不使用 channel binding）或 "y"
// （客户端支持但认为服务端不支持）。两种情况下 c= 均应为 base64(gs2Header)，
// 无额外 cbind 数据。若客户端请求真实 CB（p=），因本实现未协商 CB 而拒绝。
func (c *Conversation) verifyChannelBinding(cbind string) error {
	if strings.HasPrefix(c.gs2Header, "p=") {
		return fmt.Errorf("不支持的 channel binding 请求")
	}
	expected := b64.EncodeToString([]byte(c.gs2Header))
	if !constantTimeEqual([]byte(cbind), []byte(expected)) {
		return fmt.Errorf("channel binding 校验失败，可能为中间人攻击")
	}
	return nil
}

// deriveFakeSalt 为不存在的用户派生一个稳定但不可预测的伪盐，
// 使同一用户名多次尝试得到一致的 server-first，避免通过盐差异枚举用户。
func deriveFakeSalt(username string) []byte {
	// 用固定密钥对用户名做 HMAC，取前 SaltLen 字节；确定性且不泄露真实盐。
	mac := hmacSum([]byte("godb-scram-fake-salt-key"), []byte(username))
	return mac[:SaltLen]
}
