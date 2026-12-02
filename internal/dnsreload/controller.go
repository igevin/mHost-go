package dnsreload

import (
	"context"
	"fmt"
	"time"

	"github.com/igevin/mHost-go/internal/dnsrule"
)

// RuleSetter 是能换规则集的一方（DNS 引擎实现了它）。
type RuleSetter interface {
	// SetRules 换上新规则集。版本变化时引擎会作废缓存。
	SetRules(rules *dnsrule.RuleSet)
}

// Controller 把规则来源与 DNS 引擎接起来：规则文件变了就重载，
// UI 保存 Profile 后也走同一条路。
type Controller struct {
	source *Source
	engine RuleSetter
}

// NewController 创建控制器。
func NewController(source *Source, engine RuleSetter) *Controller {
	return &Controller{source: source, engine: engine}
}

// Reload 重新读取规则并交给引擎。UI 保存 Profile 后调用它。
//
// 规则文件本身损坏时不算失败：旧规则继续用着，把问题记进日志即可。
func (c *Controller) Reload() error {
	ruleSet, err := c.source.Load()
	if err != nil {
		if ruleSet == nil {
			return fmt.Errorf("reload DNS rules: %w", err)
		}
	}
	c.engine.SetRules(ruleSet)
	return err
}

// Watch 监视规则文件，变化了就重载，直到 ctx 取消。
func (c *Controller) Watch(ctx context.Context, interval time.Duration) error {
	return c.source.Watch(ctx, interval, func() {
		_ = c.Reload()
	})
}
