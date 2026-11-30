// Package appname 是应用名称的唯一来源。
//
// 名字出现在几处：mygo.json 的 name（进 Info.plist 的 CFBundleName 与
// CFBundleDisplayName，也就是 .app 包名、菜单栏名字与 Gatekeeper 弹窗里
// 显示的名字）、main.go 传给 mygo 的 SetName（运行时显示）、各窗口的标题。
// 这几处一旦漂移，用户在菜单栏、弹窗、Finder 里看到的就是三个不同的名字。
//
// mygo.json 是打包配置的唯一真相，Go 侧只能跟着它，所以这里只放一个常量，
// 由 TestNameMatchesMygoJSON 盯着它不漂移。
package appname

// Name 是应用名称。
const Name = "mHost-go"
