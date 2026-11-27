//go:build !ccstand_bundled_dws

package bundledws

// 默认构建（本地开发、测试 CI）不内嵌 DWS 二进制：payload 为空，
// Available() 返回 false。发布构建通过 -tags ccstand_bundled_dws 启用
// embed_*.go，并在构建前运行 scripts/fetch-bundled-dws.sh。
