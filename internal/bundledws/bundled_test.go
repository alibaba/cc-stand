package bundledws

import (
	"encoding/hex"
	"testing"
)

func TestPinnedManifest(t *testing.T) {
	m, err := Pinned()
	if err != nil {
		t.Fatalf("Pinned() 失败: %v", err)
	}
	if m.Version == "" {
		t.Fatal("pinned.json 缺少 version")
	}
	if m.ReleaseBase == "" {
		t.Fatal("pinned.json 缺少 release_base")
	}
	for _, key := range []string{"linux_amd64", "darwin_arm64", "windows_amd64", "windows_arm64"} {
		asset, ok := m.Assets[key]
		if !ok {
			t.Fatalf("pinned.json 缺少平台 %s", key)
		}
		if asset.Archive == "" {
			t.Errorf("%s: 缺少 archive", key)
		}
		for name, value := range map[string]string{
			"archive_sha256": asset.ArchiveSHA256,
			"binary_sha256":  asset.BinarySHA256,
		} {
			if _, err := hex.DecodeString(value); err != nil || len(value) != 64 {
				t.Errorf("%s: %s 不是合法 sha256: %q", key, name, value)
			}
		}
		if asset.Size <= 0 {
			t.Errorf("%s: size 必须为正", key)
		}
	}
}

// TestPayloadMode 在两种构建模式下都成立：默认构建无 payload，
// bundled 构建必须通过 SHA256 校验。
func TestPayloadMode(t *testing.T) {
	if !Available() {
		if Payload() != nil {
			t.Fatal("未内嵌时 Payload() 应为 nil")
		}
		if err := VerifyPayload(); err == nil {
			t.Fatal("未内嵌时 VerifyPayload() 应报错")
		}
		return
	}
	if len(Payload()) == 0 {
		t.Fatal("Available() 为 true 但 Payload() 为空")
	}
	if err := VerifyPayload(); err != nil {
		t.Fatalf("内嵌 DWS 二进制校验失败: %v", err)
	}
}
