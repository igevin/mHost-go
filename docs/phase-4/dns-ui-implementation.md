# Phase 4 · DNS 模式 UI（#71 第一部分）

本文说明 DNS 模式 UI 的第一部分：**DNS Profile 的管理与规则编辑**。
状态呈现、开关与加密 DNS 提示在第二部分（见文末「还没做」）。

## 信息架构

沿用源项目 mHost 的做法：**Profile 分模式管理**。

| 页面 | 管的 Profile | 规则语义 |
| --- | --- | --- |
| Hosts | `mode=hosts`，存在 `profiles/hosts/` | 改写系统 hosts 管理块 |
| DNS | `mode=dns`，存在 `profiles/dns/` | 本地 DNS server 直接作答 |

两条规则语义完全不同，混在一页会让用户以为同一条规则在两个地方都生效。
所以 DNS 是独立的一页（导航第二项）。

DNS Profile 落在 `profiles/dns/` 不是实现细节，而是前提：`dnsreload.Source`
只扫这一层，规则文件放别处运行时就看不到。

## 规则文本

一行一条规则，格式与 hosts 规则同构：

```
<ip> <domain> [<domain> ...] [# comment]
```

差别在域名写法 —— 三种模式语义不同：

| 写法 | 含义 |
| --- | --- |
| `example.com` | 精确：只匹配域名本身 |
| `.example.com` | 后缀：匹配该域名**及其任意子域** |
| `*.example.com` | 通配：只匹配子域，**不含**域名本身 |

匹配优先级：精确 > 后缀 > 通配；同类里更长的（更具体的）域名优先；
完全同级时先出现的规则优先。

新建 Profile 从模板起步，模板里写清了这三种写法，用户不必猜。

## 一套语义，三处使用

界面、服务层、运行时用的是**同一套**域名与规则语义：

```
界面编辑器 ──┐
             ├─→ internal/dnsprofile（解析/渲染 + 域名校验）
服务层  ────┘        │
                      └─→ internal/dnsrule（域名模式解析）
                              │
                              └─→ 运行时编译与匹配
```

`dnsprofile.ValidateDomain` 内部调的就是 `dnsrule.ParsePattern`：界面放行
的写法运行时一定认，运行时认的写法界面也不会拦。这条不变量由差分测试
守着（见下）。

## 交互

- **行内诊断**：编辑器把解析错误标在出错的行上（error 级），并给出行内
  提示。诊断与服务层保存用的是同一个解析器（`internal/dnsprofile`）。
- **保存**：草稿按 Profile 存在内存里，切换 Profile 不丢数据；有未保存
  改动时列表项上标 `Unsaved`，退出应用时也会被拦下（提示先保存）。
- **管理**：新建、复制、重命名、启停、删除、导入目录、导出 `.dns` 文件。
  导入逐项回报成功/跳过/失败原因，不是只给一个总数。
- **内容不合法拒绝保存**：存储里永远是合法规则；否则运行时会把写错的
  那几行静默丢掉，用户以为规则生效了。

## 差分语料

`fixtures/dns/rules-corpus.json` 是 Phase 4 的共享语料（`dnsrule`、
`dnsserver` 的测试与本 issue 的差分验收共用）。

差分测试 `TestCorpusBehaviourThroughProfileText`
（`internal/dnsserver/corpus_profile_test.go`）把语料先写成 **Profile 规则
文本**（用户在编辑器里写的东西），再走一遍完整链路：

```
语料 → 规则文本 → dnsprofile.Parse → storage.Profile
      → dnsrule.Compile → dnsserver 查询 → 与语料期望比对
```

这样验收的是「界面与运行时之间那条缝」，而不只是引擎内部行为。

## 还没做（#71 第二部分）

- DNS 状态呈现：把「应用认为的状态」与「系统实际 DNS 探测结果」合并成
  可理解的状态与恢复引导。
- 开启/停止 DNS 模式的开关（接 `dnslifecycle.Manager` 与
  `dnsruntime.Runtime`）。
- 加密 DNS 提示：系统加密 DNS 开启时提示可能绕过本地 proxy。
- 启动恢复接线（`desktop.StartupRecoverer`）与 `ErrManualRecoveryRequired`
  的可见提示。
- proxy 异常退出时的可见提示（`dnsruntime.Runtime.Errors()`）。
- #69 / #70 的真机矩阵在 UI 上的复现与记录。
