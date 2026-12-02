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
// 两种结果：
//
//   - 致命问题（规则文件坏了）：**不换规则**，旧规则继续用着，错误返回。
//     换成“部分规则”更危险：唯一的 Profile 文件损坏时，规则会静默失效，
//     用户只看到域名不再被劫持，却不知道为什么。
//   - 非致命问题（某条规则的域名非法）：规则照常更新，同时把问题返回，
//     问题不会被吞掉。
func (c *Controller) Reload() error {
	ruleSet, err := c.source.Load()
	if ruleSet == nil {
		return fmt.Errorf("reload DNS rules: %w", err)
	}
	c.engine.SetRules(ruleSet)
	return err
}

// Watch 监视规则文件，变化了就重载，直到 ctx 取消。
//
// 重载出错时调 onError（可为 nil）：规则文件损坏、规则编译失败这类问题
// 不能悄悄过去，否则用户只看到“规则突然不生效了”。
func (c *Controller) Watch(ctx context.Context, interval time.Duration, onError func(error)) error {
	return c.source.Watch(ctx, interval, func() {
		if err := c.Reload(); err != nil && onError != nil {
			onError(err)
		}
	})
}
