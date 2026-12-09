package service

import (
	"context"
	"math/rand/v2"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/logger"
)

// ProxyPool 维护进程内活跃代理快照，供未绑定代理的账号随机取用。
// 池为空时所有出站请求直连。快照由后台协程周期刷新，读路径无锁。
type ProxyPool struct {
	repo     ProxyRepository
	interval time.Duration

	mu      sync.RWMutex
	entries []Proxy // active 且未过期的代理

	stopOnce sync.Once
	stop     chan struct{}
}

// upstreamProxyPool 是进程级代理池单例，由 wire 在启动时注入。
var upstreamProxyPool atomic.Pointer[ProxyPool]

// SetUpstreamProxyPool 注入进程级代理池（启动时调用一次）。
func SetUpstreamProxyPool(pool *ProxyPool) {
	if pool == nil {
		return
	}
	upstreamProxyPool.Store(pool)
}

// NewProxyPool 创建并启动代理池后台刷新协程。
func NewProxyPool(repo ProxyRepository) *ProxyPool {
	pool := &ProxyPool{
		repo:     repo,
		interval: 30 * time.Second,
		stop:     make(chan struct{}),
	}
	pool.refresh(context.Background())
	go pool.loop()
	SetUpstreamProxyPool(pool)
	return pool
}

// Stop 停止后台刷新。
func (p *ProxyPool) Stop() {
	if p == nil {
		return
	}
	p.stopOnce.Do(func() { close(p.stop) })
}

func (p *ProxyPool) loop() {
	ticker := time.NewTicker(p.interval)
	defer ticker.Stop()
	for {
		select {
		case <-p.stop:
			return
		case <-ticker.C:
			p.refresh(context.Background())
		}
	}
}

func (p *ProxyPool) refresh(ctx context.Context) {
	if p == nil || p.repo == nil {
		return
	}
	proxies, err := p.repo.ListActive(ctx)
	if err != nil {
		logger.LegacyPrintf("service.proxy_pool", "refresh failed: %v", err)
		return
	}
	now := time.Now()
	usable := make([]Proxy, 0, len(proxies))
	for i := range proxies {
		if proxies[i].IsActive() && !proxies[i].IsExpired(now) {
			usable = append(usable, proxies[i])
		}
	}
	p.mu.Lock()
	p.entries = usable
	p.mu.Unlock()
}

// PickURL 随机返回池内一个代理的 URL；池空返回空串（直连）。
func (p *ProxyPool) PickURL() string {
	if p == nil {
		return ""
	}
	p.mu.RLock()
	n := len(p.entries)
	if n == 0 {
		p.mu.RUnlock()
		return ""
	}
	idx := rand.IntN(n)
	// 取副本再解锁，避免持锁期间被刷新覆盖。
	chosen := p.entries[idx]
	p.mu.RUnlock()
	return chosen.URL()
}

// Size 返回池内当前可用代理数量。
func (p *ProxyPool) Size() int {
	if p == nil {
		return 0
	}
	p.mu.RLock()
	defer p.mu.RUnlock()
	return len(p.entries)
}

// accountBoundProxyURL 返回账号绑定代理的 URL；未绑定或代理不可用返回空串。
func accountBoundProxyURL(account *Account) string {
	if account == nil {
		return ""
	}
	if account.ProxyID == nil {
		return ""
	}
	if account.Proxy == nil {
		return ""
	}
	return account.Proxy.URL()
}

// resolveUpstreamProxyURL 统一的出站代理解析入口：
//  1. 账号绑定了代理（且代理已加载）→ 用绑定的代理；
//  2. 未绑定 → 从进程代理池随机取一个；
//  3. 池空 → 返回空串（直连）。
//
// 池内取出的代理与绑定代理的持久化语义互不影响：这里只决定本次请求的
// 出站路径，不写回账号。
func resolveUpstreamProxyURL(account *Account) string {
	if url := accountBoundProxyURL(account); url != "" {
		return url
	}
	if pool := upstreamProxyPool.Load(); pool != nil {
		return pool.PickURL()
	}
	return ""
}

// ResolveUpstreamProxyURL 是 resolveUpstreamProxyURL 的导出形式，
// 供 repository 层等无法访问包内部函数的调用方使用。
func ResolveUpstreamProxyURL(account *Account) string {
	return resolveUpstreamProxyURL(account)
}
