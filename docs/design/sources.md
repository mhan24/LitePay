# 设计资料与 Skill 调用策略

本文件记录 LitePay 界面与交互审查所依据的外部参考资料（均于 2026-11-30 按七个上游仓库默认分支 HEAD 核对过 README、指引及分发方式），适用于 Go 服务端模板、原生 HTML/CSS/JS 与严格 CSP 环境。项目以只读方式查阅这些参考，开发时可从仓库根目录执行 `sh scripts/design-source.sh --list` 查看入口，或运行 `sh scripts/design-source.sh vercel-web` 等命令读取原文（注：各条目里的安装指令仅用于说明上游分发方式，不在本仓库直接安装运行）。

## 按任务选入口

| 触发场景 | 选用的参考资料 | 产出要求与适用边界 |
| --- | --- | --- |
| 已有页面阅读顺序有争议，或画面显得模板化 | Impeccable critique | 给出实际截图、受阻任务与可定位到组件的修改建议；已有本地规范能覆盖的小修直接动手改 |
| 表单、键盘焦点、浅深色或触控细节改动 | Vercel web-design-guidelines | 按改动文件核对 HTML 语义与键盘行为，并在浏览器实测；与 Impeccable audit 重合时只选一份清单 |
| 某项交互缺少本地先例（如多字段校验反馈） | UI UX Pro Max 的 UX 数据 | 仅检索具体交互问题，不单独生成平行设计文档 |
| 新增面向新角色或全新流程的页面 | Anthropic frontend-design | 先定义使用者、任务与内容，再定设计方向；需要对齐文档结构时参考 awesome-design-md |
| 需要探索独立品牌展示页 | Taste Skill | 仅借鉴展示页构图与多视口测试方法；交易页面继续维持工具所需的紧凑密度，与 frontend-design 二选一 |
| 现有过渡或动效影响状态辨识与操作速度 | Emil review-animations | 明确动画传达的语义，检查 `prefers-reduced-motion` 与重复触发，并在浏览器复测 |
| 日常文案、数字溢出、组件复用或纯后端开发 | 本地 [DESIGN.md](../../DESIGN.md) 与工程规范 | 无需引入外部 Skill，所有设计取舍以项目内用户确认为准 |

同一任务涉及多个层面时分阶段选用主参考：例如先用 critique 梳理金额信息层次，修复后再用 web-design-guidelines 核查键盘可达性。外部建议若与业务准确性、资金安全、可访问性或用户已确认决定冲突，一律以项目需求为先；仅采纳能明确改善当前任务的建议，多份资料指出同一问题时合并登记。

## 上游参考明细

### Impeccable

核对提交 `89dd7ea1627fa5a68fc528212293fa9e46ee8972`（Node ≥18.19，Apache-2.0 许可证）。上游提供 `npx impeccable install` 或项目级 `.agents/skills/impeccable`，LitePay 仅直接查阅其中的 [critique](https://github.com/pbakaus/impeccable/blob/89dd7ea1627fa5a68fc528212293fa9e46ee8972/.agents/skills/impeccable/reference/critique.md) 与 [audit](https://github.com/pbakaus/impeccable/blob/89dd7ea1627fa5a68fc528212293fa9e46ee8972/.agents/skills/impeccable/reference/audit.md) 两份指引。因上游理念源自 Anthropic frontend-design，单轮页面审查任选其一即可。[README](https://github.com/pbakaus/impeccable/blob/89dd7ea1627fa5a68fc528212293fa9e46ee8972/README.md) · [package.json](https://github.com/pbakaus/impeccable/blob/89dd7ea1627fa5a68fc528212293fa9e46ee8972/package.json)

安全与合规边界：上游安装流程可注册编辑钩子、下载检测引擎，其 Live 模式可能启动绕过沙箱和审批的本地代理，新建视觉方向时还可能联网请求目录。LitePay 审查流程**不安装钩子、不启用 Live 模式、不放宽支付页 CSP**；如将来分发其中的文件，须按许可证保留声明。[Live 模式说明](https://github.com/pbakaus/impeccable/blob/89dd7ea1627fa5a68fc528212293fa9e46ee8972/README.md#live-mode) · [LICENSE](https://github.com/pbakaus/impeccable/blob/89dd7ea1627fa5a68fc528212293fa9e46ee8972/LICENSE) · [NOTICE](https://github.com/pbakaus/impeccable/blob/89dd7ea1627fa5a68fc528212293fa9e46ee8972/NOTICE.md)

### UI UX Pro Max

核对提交 `8dcc92c1970fa40d204dcdcce42bda9862371501`（MIT 许可证，数据库内外部字体另有独立许可元数据）。上游通过 `ui-ux-pro-max-cli`（`uipro init --ai codex`）安装模板，实际检索只需 Python 3 标准库。我们在该提交的临时检出目录运行下述命令，已验证可用于查找「可聚焦的错误摘要」等具体交互模式，无需在 LitePay 仓内安装 CLI：[README](https://github.com/nextlevelbuilder/ui-ux-pro-max-skill/blob/8dcc92c1970fa40d204dcdcce42bda9862371501/README.md) · [检索脚本](https://github.com/nextlevelbuilder/ui-ux-pro-max-skill/blob/8dcc92c1970fa40d204dcdcce42bda9862371501/src/ui-ux-pro-max/scripts/search.py)

```sh
python3 -IB src/ui-ux-pro-max/scripts/search.py 'error summary validation' --domain ux --max-results 1
```

不要使用 `--persist` 生成平行设计文档，也不通过 `--tokens` 导出第二套 Token。上游仅维护最新发行版和 `main` 分支的安全修复，升级前须核对脚本与数据变更。[安全说明](https://github.com/nextlevelbuilder/ui-ux-pro-max-skill/blob/8dcc92c1970fa40d204dcdcce42bda9862371501/SECURITY.md) · [LICENSE](https://github.com/nextlevelbuilder/ui-ux-pro-max-skill/blob/8dcc92c1970fa40d204dcdcce42bda9862371501/LICENSE) · [字体许可](https://github.com/nextlevelbuilder/ui-ux-pro-max-skill/blob/8dcc92c1970fa40d204dcdcce42bda9862371501/src/ui-ux-pro-max/data/google-font-licenses.json)

### Taste Skill

核对提交 `952435f63acece7d2fcb4b4d3c1786c1c43603e0`（MIT 许可证，Node 22+ 与 Chrome/Edge/Chromium）。上游提供 `npx skills add https://github.com/Leonxlnx/taste-skill --skill design-taste-frontend` 与 Codex 插件，聚焦企业官网展示页（迁移至其他仓库的旧技能未纳入范围）。[README](https://github.com/Leonxlnx/taste-skill/blob/952435f63acece7d2fcb4b4d3c1786c1c43603e0/README.md)

LitePay 仅借鉴其「真实页面 + 多视口截图 + 修复后复查」方法。上游面向营销页的每屏一节、首屏动效及摄影素材会挤占付款核心信息，其 Stop 钩子与外链图片/字体也不适用于高安全收银台。因此交易与后台页面不运行其宣传页完工检查，也不引入外部静态资源。[SKILL.md](https://github.com/Leonxlnx/taste-skill/blob/952435f63acece7d2fcb4b4d3c1786c1c43603e0/skills/taste-skill/SKILL.md) · [LICENSE](https://github.com/Leonxlnx/taste-skill/blob/952435f63acece7d2fcb4b4d3c1786c1c43603e0/LICENSE) · [示例照片来源](https://github.com/Leonxlnx/taste-skill/blob/952435f63acece7d2fcb4b4d3c1786c1c43603e0/examples/v2/CREDITS.md)

### Anthropic Skills

核对提交 `e4bb5d960d87126ff3b3a8af1a104b7db67560ba`（`frontend-design` 与 `webapp-testing` 目录各自附 Apache-2.0 许可证）。官方安装路径为 `/plugin marketplace add anthropics/skills` 后选择 `example-skills@anthropic-agent-skills`；LitePay 直接阅读其 Markdown 指引用于 Go 模板工作流，无需 Claude 运行时。[README](https://github.com/anthropics/skills/blob/e4bb5d960d87126ff3b3a8af1a104b7db67560ba/README.md) · [frontend-design 许可](https://github.com/anthropics/skills/blob/e4bb5d960d87126ff3b3a8af1a104b7db67560ba/skills/frontend-design/LICENSE.txt) · [webapp-testing 许可](https://github.com/anthropics/skills/blob/e4bb5d960d87126ff3b3a8af1a104b7db67560ba/skills/webapp-testing/LICENSE.txt)

`frontend-design` 用于从业务角色、阅读任务与真实内容推演视觉方向；`webapp-testing` 说明如何用 Playwright 验证渲染页面，实际测试仍由本仓库的 `TestVisualReview` 夹具承担（轮询页等待具体支付状态或控件就绪，不依赖长时间网络空闲）。[frontend-design](https://github.com/anthropics/skills/blob/e4bb5d960d87126ff3b3a8af1a104b7db67560ba/skills/frontend-design/SKILL.md) · [webapp-testing](https://github.com/anthropics/skills/blob/e4bb5d960d87126ff3b3a8af1a104b7db67560ba/skills/webapp-testing/SKILL.md) · [with_server.py](https://github.com/anthropics/skills/blob/e4bb5d960d87126ff3b3a8af1a104b7db67560ba/skills/webapp-testing/scripts/with_server.py)

### VoltAgent Awesome DESIGN.md

核对提交 `fcc70284932276d085f01ef9f83edde90b1258cb`（MIT 许可证，品牌视觉身份归各原品牌所有）。该资料集将设计规范拆解为色彩、表面、字体、状态与组件场景，适合存放于项目根目录供各类工具直接阅读。LitePay 借鉴了 Wise 条目的文档结构组织根 [DESIGN.md](../../DESIGN.md)，不下载外链字体或复刻第三方品牌资产。[README](https://github.com/VoltAgent/awesome-design-md/blob/fcc70284932276d085f01ef9f83edde90b1258cb/README.md) · [Wise 文档样例](https://github.com/VoltAgent/awesome-design-md/blob/fcc70284932276d085f01ef9f83edde90b1258cb/design-md/wise/DESIGN.md)

注：项目曾于 2026-11-30 将其中的 Stripe 条目（`scripts/design-source.sh stripe`）作为早期视觉参考，该参考已于 2026-12-03 被用户正式否决并取代；当前视觉规范全面采用 LitePay 自有的 **Warm Ledger Slate & Clearing Emerald** 体系，详见 [DESIGN.md](../../DESIGN.md) 与[审美反馈](feedback.md)。

### Vercel Agent Skills

核对提交 `5a37a6329fbad3666c3207392a6a7c0110e92efb`（MIT 许可证，官方安装命令 `npx skills add vercel-labs/agent-skills`）。所选 `web-design-guidelines` 目录仅含两个 Markdown 文件（已核对规则文件 SHA-256 与 `SKILL.md` 一致），提供语义 HTML、键盘焦点、触屏与深色模式的检查清单，适合直接指导 Go 模板与原生 CSS/JS 开发，不引入框架特定规则。[README](https://github.com/vercel-labs/agent-skills/blob/5a37a6329fbad3666c3207392a6a7c0110e92efb/README.md) · [SKILL.md](https://github.com/vercel-labs/agent-skills/blob/5a37a6329fbad3666c3207392a6a7c0110e92efb/skills/web-design-guidelines/SKILL.md)

### Emil Kowalski Skills

核对提交 `cdc447ac47ade70daa931b5134a56f9ba0b26e95`（MIT 许可证，提供 `npx skills@latest add emilkowalski/skills` 与 Claude Code 插件）。LitePay 仅参考 `review-animations` 及其 `STANDARDS.md` 审查原生 CSS 过渡（付款等待、到账结果和后台高频操作优先即时反馈，不引入额外动画库），并参考 `learn-taste` 的「仅记录用户明确确认或拒绝的决策」原则维护项目内的[审美反馈](feedback.md)，不跨项目或跨系统读写偏好文件。[README](https://github.com/emilkowalski/skills/blob/cdc447ac47ade70daa931b5134a56f9ba0b26e95/README.md) · [STANDARDS.md](https://github.com/emilkowalski/skills/blob/cdc447ac47ade70daa931b5134a56f9ba0b26e95/skills/review-animations/STANDARDS.md) · [learn-taste](https://github.com/emilkowalski/skills/blob/cdc447ac47ade70daa931b5134a56f9ba0b26e95/skills/learn-taste/SKILL.md) · [LICENSE](https://github.com/emilkowalski/skills/blob/cdc447ac47ade70daa931b5134a56f9ba0b26e95/LICENSE)

## 更新固定版本

需引入新规则时，先对比旧 SHA 与候选提交的文档、许可证、脚本、依赖、网络请求及写入范围，仅摘取解决当前问题的部分，同步更新本页固定链接、只读脚本与本地规范，并用同一合成订单夹具复跑截图和测试。引用外部资料不代表授予执行外部代码、读取本地凭据或外传页面数据的权限；上述核查仅针对所选文档入口与已知安装行为，不构成对七个仓库全量代码的完整安全审计。
