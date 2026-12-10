package bridge

import (
	"github.com/alibaba/cc-stand/platform/dingtalkdws"
	"context"

	"fmt"

	"github.com/alibaba/cc-stand/internal/bundledws"
)

// BundledDWSInstall 描述一次 bundled DWS 落盘结果。
type BundledDWSInstall = dingtalkdws.BundledDWSInstall

// bundledDWSPayload 提供待落盘的 DWS 二进制。默认读取构建内嵌资产；
// 测试注入 fake payload，保证 CI 容器无资产文件时也可验证安装逻辑。
var bundledDWSPayload = func() ([]byte, error) {
	if !bundledws.Available() {
		return nil, fmt.Errorf("当前 cc-stand 构建未内嵌 DWS 二进制（平台 %s），请走在线安装", bundledws.PlatformKey())
	}
	if err := bundledws.VerifyPayload(); err != nil {
		return nil, err
	}
	return bundledws.Payload(), nil
}

func EnsureBundledDWS(ctx context.Context) (*BundledDWSInstall, error) {
	return dingtalkdws.EnsureBundled(ctx, bundledDWSPayload)
}

// EnsureBundledWindowsDWS 把 Windows 发布产物内嵌的官方 dws.exe 落盘到
// 配置的 bin 路径。Windows 没有 unix wrapper，因此直接安装 dws.exe。
func EnsureBundledWindowsDWS(ctx context.Context, target string) (*dingtalkdws.WindowsInstallResult, error) {
	if !bundledws.Available() {
		return nil, fmt.Errorf("当前 cc-stand 构建未内嵌 DWS 二进制（平台 %s）；请使用 Windows 发布产物", bundledws.PlatformKey())
	}
	asset, err := bundledws.PinnedAsset()
	if err != nil {
		return nil, err
	}
	return dingtalkdws.InstallBundledWindowsDWS(ctx, target, dingtalkdws.WindowsBundledInstallOptions{
		Payload:        bundledws.Payload(),
		ExpectedSHA256: asset.BinarySHA256,
	})
}
