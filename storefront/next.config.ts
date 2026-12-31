import type { NextConfig } from 'next';
import path from 'node:path';

// standalone 输出用于容器镜像（Dockerfile）；outputFileTracingRoot 指向仓库根（pnpm workspace 根）。
const nextConfig: NextConfig = {
  reactStrictMode: true,
  poweredByHeader: false,
  output: 'standalone',
  outputFileTracingRoot: path.join(process.cwd(), '..'),
};

export default nextConfig;
