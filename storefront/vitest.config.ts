import { defineConfig } from 'vitest/config';
import path from 'node:path';

// 主题引擎为纯 TS + 少量 react-dom/server 渲染测试，使用 node 环境即可。
export default defineConfig({
  resolve: {
    alias: {
      '@': path.resolve(__dirname, '.'),
    },
  },
  test: {
    environment: 'node',
    include: ['tests/**/*.test.{ts,tsx}'],
    globals: false,
  },
});
