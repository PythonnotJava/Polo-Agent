import { defineConfig } from 'vite';
import react from '@vitejs/plugin-react';

// 构建输出到 cmd/polo/cli/webdist（Wails 用 go:embed 打包进二进制）。
export default defineConfig({
  plugins: [react()],
  base: './',
  build: {
    outDir: '../cmd/polo/cli/webdist',
    emptyOutDir: true,
    sourcemap: false,
  },
  server: {
    port: 5173,
  },
});
