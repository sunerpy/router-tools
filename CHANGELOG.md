# Changelog

## [0.2.0](https://github.com/sunerpy/router-tools/compare/v0.1.1...v0.2.0) (2026-12-14)


### Features

* **ssh:** 主机密钥变化时显示新旧指纹并可确认替换 ([#17](https://github.com/sunerpy/router-tools/issues/17)) ([932a52f](https://github.com/sunerpy/router-tools/commit/932a52f8cd0f4494f7aac8893f7a901f85090aff))


### Bug Fixes

* **backup:** 备份记录 UBI 卷映射设备而不读取 ([#16](https://github.com/sunerpy/router-tools/issues/16)) ([8f173f5](https://github.com/sunerpy/router-tools/commit/8f173f5ae9a7522a7e9410f0bb7f7bdfe5cba35f))
* **enable:** MAC 请求按规范时限等待，无应答时仍核对 SSH ([#15](https://github.com/sunerpy/router-tools/issues/15)) ([fb4cd6a](https://github.com/sunerpy/router-tools/commit/fb4cd6a8cfebfe0231ebf56bed1b639ce35d2f07))
* **gui:** 向导执行结果写明每一步实际完成的内容 ([#19](https://github.com/sunerpy/router-tools/issues/19)) ([e61ff65](https://github.com/sunerpy/router-tools/commit/e61ff65ba9966a15ca91bb260efff7a7b4d41392))
* **persist:** 软固化保留 Dropbear 主机密钥 ([#18](https://github.com/sunerpy/router-tools/issues/18)) ([0423b5c](https://github.com/sunerpy/router-tools/commit/0423b5ce96a35a58722dc6710fd653b1c6bb59c2))

## [0.1.1](https://github.com/sunerpy/router-tools/compare/v0.1.0...v0.1.1) (2026-11-27)


### Bug Fixes

* **gui:** 桌面端记录自身版本号 ([#11](https://github.com/sunerpy/router-tools/issues/11)) ([361127c](https://github.com/sunerpy/router-tools/commit/361127c2f1a8e1db368f7853c4fd6779ba654f14))

## 0.1.0 (2026-11-27)


### Features

* **agents:** Agent skill 与各宿主接入配置 ([#8](https://github.com/sunerpy/router-tools/issues/8)) ([a6421de](https://github.com/sunerpy/router-tools/commit/a6421de50e38228dd29d05504833056bb89c7773))
* **core:** 初始化 routerctl 命令行与 Router Tools 桌面客户端 ([6e0d192](https://github.com/sunerpy/router-tools/commit/6e0d192ca7af3e56a5ef6f02804e2a4686d88364))
* **credentials:** 应用内加密保存密码 ([#5](https://github.com/sunerpy/router-tools/issues/5)) ([1103442](https://github.com/sunerpy/router-tools/commit/1103442d73670d1b0c89d1103e1370530b4e20cd))
* **device:** 设备目录与按 profile 分派 ([#3](https://github.com/sunerpy/router-tools/issues/3)) ([8cee26c](https://github.com/sunerpy/router-tools/commit/8cee26ca1d808baa7e3a3fcae62d1e464720b096))
* **guide:** 引导检测与按需执行，写入前记录恢复状态 ([#4](https://github.com/sunerpy/router-tools/issues/4)) ([39ed985](https://github.com/sunerpy/router-tools/commit/39ed9857948042c2752d3576b60f33b6d6a21e73))
* **gui:** 桌面端 Agent 接入开关与配置 ([#9](https://github.com/sunerpy/router-tools/issues/9)) ([470b279](https://github.com/sunerpy/router-tools/commit/470b2794727e562dfdd5eba232eb49d5c1408499))
* **gui:** 桌面端引导流程、维护页与深度固化状态检查 ([#6](https://github.com/sunerpy/router-tools/issues/6)) ([adc925d](https://github.com/sunerpy/router-tools/commit/adc925ded3f49121ebb45341d426ceeafd348d49))
* **mcp:** routerctl mcp 提供 stdio 与 Streamable HTTP 的 MCP 服务 ([#7](https://github.com/sunerpy/router-tools/issues/7)) ([c289553](https://github.com/sunerpy/router-tools/commit/c289553bc89d1c91ee3b99dbc2f4228d057f5238))
