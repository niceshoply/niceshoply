import type { NextConfig } from 'next';
import path from 'node:path';

// Next 的 standalone 文件追踪在 Windows 上会为 pnpm 依赖创建符号链接，
// 无符号链接权限的环境会以 EBADF 失败。生产镜像在 Linux 容器中构建，保留 standalone；
// Windows 本地（如 CI/dev）仅验证编译、类型与页面生成。
const isWindows = process.platform === 'win32';

const nextConfig: NextConfig = {
  reactStrictMode: true,
  poweredByHeader: false,
  ...(isWindows
    ? {}
    : {
        output: 'standalone' as const,
        outputFileTracingRoot: path.join(process.cwd(), '..'),
        // 默认主题包由服务端运行时从 themes/ 读取，需要纳入 standalone 文件追踪。
        outputFileTracingIncludes: {
          '/**/*': ['./themes/**/*'],
        },
      }),
};

export default nextConfig;
