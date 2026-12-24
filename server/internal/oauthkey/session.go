package oauthkey

import (
	"crypto/rand"
	"encoding/base64"
	"sync"
	"time"
)

// RandomToken n 字节随机数的 base64url（无 padding）编码——授权链接的
// state / code_verifier 与设备会话 ID 共用
func RandomToken(n int) (string, error) {
	buf := make([]byte, n)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(buf), nil
}

// SessionStore 待完成登录会话存储（state → 供应商负载 T）：PKCE verifier、
// 设备码会话等共用。内建 TTL 过期清理、单用户与全局上限淘汰（超出淘汰最早
// 过期者）、一次性消费与跨用户校验原语；负载类型由供应商自定义。
type SessionStore[T any] struct {
	mu      sync.Mutex
	entries map[string]SessionEntry[T]
	opts    SessionOptions
}

// SessionEntry 一条待完成登录会话
type SessionEntry[T any] struct {
	Data      T // 供应商负载（PKCE verifier / 设备码会话等）
	UserID    int64
	ExpiresAt time.Time
}

// SessionOptions 会话存储上限（TTL 在 Put 时逐条指定）
type SessionOptions struct {
	MaxPerUser int // 单用户待完成会话上限（超出淘汰最早的，防内存表被刷满）
	MaxTotal   int // 全局待完成会话上限（防多用户场景下内存无界增长）
}

// NewSessionStore 构造会话存储
func NewSessionStore[T any](opts SessionOptions) *SessionStore[T] {
	return &SessionStore[T]{
		entries: map[string]SessionEntry[T]{},
		opts:    opts,
	}
}

// Put 存入会话：先清理过期项并执行单用户与全局上限淘汰（淘汰最早过期的，
// 使插入后总量恰好压在上限），再落盘
func (s *SessionStore[T]) Put(state string, data T, userID int64, ttl time.Duration) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.gcLocked()
	s.capUserLocked(userID)
	s.capTotalLocked()
	s.entries[state] = SessionEntry[T]{
		Data:      data,
		UserID:    userID,
		ExpiresAt: time.Now().Add(ttl),
	}
}

// Peek 查看会话（不消费）：返回负载、归属用户与有效期；过期项视同不存在并清理
func (s *SessionStore[T]) Peek(state string) (T, int64, time.Time, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	e, ok := s.entries[state]
	if !ok {
		var zero T
		return zero, 0, time.Time{}, false
	}
	if time.Now().After(e.ExpiresAt) {
		delete(s.entries, state)
		var zero T
		return zero, 0, time.Time{}, false
	}
	return e.Data, e.UserID, e.ExpiresAt, true
}

// Remove 删除会话（一次性消费；不存在时 no-op）
func (s *SessionStore[T]) Remove(state string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.entries, state)
}

// Mutate 持锁就地修改负载（设备码轮询节流 / 间隔调整等）；会话不存在返回 false
func (s *SessionStore[T]) Mutate(state string, fn func(p *T)) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	e, ok := s.entries[state]
	if !ok {
		return false
	}
	fn(&e.Data)
	s.entries[state] = e
	return true
}

// UpdateIf 持锁条件修改：会话存在且 cond(当前负载) 为真时执行 fn 修改并返回
// true；cond 为假返回 false（不修改）。用于"节流窗口外才放行"类原子判定
func (s *SessionStore[T]) UpdateIf(state string, cond func(p *T) bool, fn func(p *T)) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	e, ok := s.entries[state]
	if !ok {
		return false
	}
	if !cond(&e.Data) {
		return false
	}
	fn(&e.Data)
	s.entries[state] = e
	return true
}

// MatchUnique 返回该用户唯一一条未过期会话的 state（数量≠1 返回 false）；
// 用于"仅粘贴了纯 code 且当前用户恰有一条会话"的自动匹配
func (s *SessionStore[T]) MatchUnique(userID int64) (string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.gcLocked()
	matched, count := "", 0
	for st, e := range s.entries {
		if e.UserID != userID {
			continue
		}
		matched = st
		count++
	}
	return matched, count == 1
}

// Snapshot 全量副本（测试断言用）
func (s *SessionStore[T]) Snapshot() map[string]SessionEntry[T] {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make(map[string]SessionEntry[T], len(s.entries))
	for st, e := range s.entries {
		out[st] = e
	}
	return out
}

// gcLocked 清理过期会话（调用方持 s.mu）
func (s *SessionStore[T]) gcLocked() {
	now := time.Now()
	for st, e := range s.entries {
		if now.After(e.ExpiresAt) {
			delete(s.entries, st)
		}
	}
}

// capUserLocked 用户会话达上限时淘汰最早过期的（调用方持 s.mu）
func (s *SessionStore[T]) capUserLocked(userID int64) {
	if s.opts.MaxPerUser <= 0 {
		return
	}
	for {
		n, oldest := 0, ""
		var oldestAt time.Time
		for st, e := range s.entries {
			if e.UserID != userID {
				continue
			}
			n++
			if oldest == "" || e.ExpiresAt.Before(oldestAt) {
				oldest, oldestAt = st, e.ExpiresAt
			}
		}
		if n < s.opts.MaxPerUser || oldest == "" {
			return
		}
		delete(s.entries, oldest)
	}
}

// capTotalLocked 全局会话达上限时淘汰最早过期的（调用方持 s.mu）
func (s *SessionStore[T]) capTotalLocked() {
	if s.opts.MaxTotal <= 0 {
		return
	}
	for len(s.entries) >= s.opts.MaxTotal {
		oldest := ""
		var oldestAt time.Time
		for st, e := range s.entries {
			if oldest == "" || e.ExpiresAt.Before(oldestAt) {
				oldest, oldestAt = st, e.ExpiresAt
			}
		}
		if oldest == "" {
			return
		}
		delete(s.entries, oldest)
	}
}
