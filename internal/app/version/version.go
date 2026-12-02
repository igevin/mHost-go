// Package version 是应用版本号的唯一来源。
//
// 版本号同时出现在三处：mygo.json（打包时进 Info.plist 与 DMG 文件名）、
// 应用运行时显示的版本、写进数据目录 manifest 的 AppVersion。三处必须一致，
// 所以 Go 侧只认这一个常量，并由 TestVersionMatchesMygoJSON 盯着它与
// mygo.json 不漂移。
//
// 改版本时改两处：这里的常量，和仓库根目录的 mygo.json。
package version

// Version 是应用版本。发布线用 v 前缀的 tag（如 v0.1.2、v0.1.2-alpha），
// 与本常量保持一致：verify 脚本会拿 tag 去掉 v 前缀后与本常量比对，
// 对不上就直接拒绝发布。
const Version = "0.1.2"
