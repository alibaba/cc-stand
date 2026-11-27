// Package bundledws 承载发版时钉住的 DWS 官方二进制。
//
// 构建 tag ccstand_bundled_dws（release/desktop 构建）下，按平台 embed
// internal/bundledws/assets/<goos>_<goarch>/dws；默认构建不带 payload，
// Available() 返回 false，所有安装路径回退到在线安装。
//
// 资产文件不入库，由 scripts/fetch-bundled-dws.sh 在发布构建前按
// pinned.json 下载并做 SHA256 校验。
package bundledws

import (
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"runtime"
)

//go:embed pinned.json
var pinnedJSON []byte

// payload 由带构建 tag 的平台文件赋值。
var payload []byte

type Asset struct {
	Archive       string `json:"archive"`
	ArchiveSHA256 string `json:"archive_sha256"`
	BinarySHA256  string `json:"binary_sha256"`
	Size          int64  `json:"size"`
}

type Manifest struct {
	Version     string           `json:"version"`
	ReleaseBase string           `json:"release_base"`
	Assets      map[string]Asset `json:"assets"`
}

func Pinned() (Manifest, error) {
	var m Manifest
	if err := json.Unmarshal(pinnedJSON, &m); err != nil {
		return Manifest{}, fmt.Errorf("bundledws: 解析 pinned.json: %w", err)
	}
	return m, nil
}

// PlatformKey 返回当前构建目标对应的 assets 键，例如 linux_amd64。
func PlatformKey() string {
	return runtime.GOOS + "_" + runtime.GOARCH
}

// Available 报告当前构建是否内嵌了本平台的 DWS 二进制。
func Available() bool {
	return len(payload) != 0
}

// Payload 返回内嵌的 DWS 二进制内容；未内嵌时返回 nil。
func Payload() []byte {
	return payload
}

// PinnedAsset 返回当前平台的钉住资产清单。
func PinnedAsset() (Asset, error) {
	m, err := Pinned()
	if err != nil {
		return Asset{}, err
	}
	asset, ok := m.Assets[PlatformKey()]
	if !ok {
		return Asset{}, fmt.Errorf("bundledws: pinned.json 缺少平台 %s", PlatformKey())
	}
	return asset, nil
}

// VerifyPayload 校验内嵌二进制的 SHA256 与钉住值一致。
func VerifyPayload() error {
	if !Available() {
		return fmt.Errorf("bundledws: 当前构建未内嵌 DWS 二进制")
	}
	asset, err := PinnedAsset()
	if err != nil {
		return err
	}
	sum := sha256.Sum256(payload)
	if actual := hex.EncodeToString(sum[:]); actual != asset.BinarySHA256 {
		return fmt.Errorf("bundledws: 内嵌 DWS 二进制 sha256 %s 与钉住值 %s 不符", actual, asset.BinarySHA256)
	}
	return nil
}
