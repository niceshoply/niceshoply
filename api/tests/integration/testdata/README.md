# 主题管理集成测试夹具

## `theme-kit-starter-theme.zip`

- 来源：`niceshoply-theme-kit` 内置模板 `templates/starter-theme` 经 theme-kit CLI 打包生成的真实产物（`format: niceshoply-theme-artifact`，`formatVersion: 1`）。
- 生成命令（工作区根）：
  ```powershell
  node niceshoply-theme-kit/dist/cli/index.js package niceshoply-theme-kit/templates/starter-theme --out <临时目录>
  ```
  若 `niceshoply-theme-kit/dist` 不存在，先执行 `pnpm -C niceshoply-theme-kit build`。
- 主题：`com.niceshoply.starter`，版本 `1.0.0`
- ZIP 文件大小：10222 bytes
- ZIP 文件 SHA-256：`8b42a8abe4e9b23badbe2bd1516767cf7c0a66a2449ffa9ca16a29820cc2a7d0`
- 产物规范化 checksum（`manifest.json.checksum`，同时是服务端存储 checksum）：
  `sha256:e8c348a91d6c946eb56688c3ca16902039770c6ecffdb786b2a8d3682b65423a`
- 包含 18 个主题文件（`theme.json`、`config/settings_schema.json`、`config/settings_data.json`、11 个模板、2 个 locale、`assets/logo.svg`、`preview.png`）。
