//go:build !darwin

package desktop

// revealInFinder 在 Finder 里打开一个目录或文件。
//
// 非 macOS 平台没有 Finder：不做任何事，也不报错（应用只发布 darwin
// 构建，这个分支只是让别的平台也能编译过）。
func revealInFinder(path string) error {
	return nil
}
