# 公开签名证书（当前未接进发布链路）

这里的两个文件是项目自己的**自签名代码签名证书**与其 SHA-1 指纹。

**当前状态：没有接进发布链路。** 发布出来的包一律是 ad-hoc 自签名（签名里没有
证书），CI 不再导入证书，Release 也不再附带 `.cer` 文件。这跟参照项目 mHost
一致，也是 2026-11-30 真机验证后的决定。

原因：自签名证书**解决不了 Gatekeeper 的提示措辞**。用证书签过的包，macOS 会按
「未公证的第三方开发者应用」处理，双击 DMG 就被拦在「Apple 无法检查是否包含
恶意软件」上；Apple 要求公证必须用 Developer ID 证书，自签名证书没有公证资格。
ad-hoc 签名走的是温和的提示，与 mHost 一致。

想彻底零弹窗，需要 Apple Developer Program 的 Developer ID 证书 + Apple 公证 +
stapling，那要付费账号。

## 留着做什么

- 哪天有了 Developer ID 之前的过渡方案，或者别的项目要用同一套流程，可以直接复用；
- 相关的脚本（`scripts/create-signing-cert.sh`、`scripts/import-signing-cert.sh`）
  与它们的测试都还在仓库里，CI 仍然在跑那些测试；
- 也留个记录：这条路走不通，原因如上。

注意：这两个文件不会被打进 app 包（`mygo.json` 的 `resourcesExclude` 里排除了
`signing` 目录）。
