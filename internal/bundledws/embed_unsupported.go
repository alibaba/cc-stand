//go:build ccstand_bundled_dws && !((linux && amd64) || (darwin && arm64) || (windows && amd64) || (windows && arm64))

package bundledws

// 该平台不在 bundled 范围内（当前为 linux/amd64、darwin/arm64、
// windows/amd64、windows/arm64）。payload 保持为空，Available() 返回 false，
// 安装路径回退到在线安装。
