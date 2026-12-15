---
name: regression-report
description: PR 回归测试 + 真实浏览器实操 + 截图 + 中文 HTML 测试报告的标准流程。当用户要求"回归测试一遍并出测试报告"、"在真实浏览器中操作相关功能然后截图"、"回归报告"、"验证 PR 改动"时使用。覆盖 Go 定向回归、前端定向单测、全量 e2e、PR 专属浏览器实操、报告组装与公网发布。
---

# PR 回归测试报告（标准流程）

在 dev（或用户指定分支）上对若干 PR 的改动做完整回归：定向测试 + 全量 e2e + 真实浏览器实操用户路径 + 截图，产出中文 HTML 报告并提供公网链接。

## 产出物标准

每次报告固定产出到 `web/test-report/`（该目录已被 `web/.gitignore` 忽略 —— 报告是生成产物，不提交入库）：

```
web/test-report/
  index.html          中文总报告（手写，模板要点见下）
  full-report/        全量 e2e 运行的 Playwright HTML 报告（拷贝自 web/integration-report）
  pr-report/          PR 实操运行的 Playwright HTML 报告
  mobile-report/      （可选）移动视口实操运行的报告
  screenshots/        全部截图，命名 prXX-NN-描述.png；移动端用 prXXm-NN-描述.png
```

## 执行步骤

0. **定位改动**：确认目标分支包含 PR 的提交（`git merge-base --is-ancestor <sha> <branch>`），列出每个 PR 的提交与改动文件，明确每个 PR 的回归点（写进报告）。
1. **Go 定向回归**：只跑改动涉及的包，如 `go test ./common/... ./controller/... ./middleware/... ./model/...`。
2. **前端定向单测**：`cd web && bunx vitest run <PR 相关的 coverage-tests 文件>`。
3. **全量 e2e**：`cd web && bun run e2e:integration`（运行细节见 e2e-integration skill）。环境性失败（如沙箱访问 api.github.com 403）要归因，在报告中标注"非产品缺陷"。
4. **PR 实操 spec**：新建临时 spec `web/e2e-integration/specs/31-<topic>.spec.ts`（31+ 编号避开现有 spec），`bun run e2e:integration -- --grep "<describe 名>"` 只跑该文件。用真实浏览器按用户操作路径完整走一遍功能，每步 `page.screenshot({ path: "integration-results/<tag>-shots/NN-描述.png" })`；需要服务端断言时用 Node 侧 fetch + Bearer（见坑 2）。操作中遇到失败先判断是测试脚本问题还是产品缺陷，脚本问题修脚本（定位冲突见坑 3）。
5. **删除临时 spec**：跑完必须删除，上游测试文件保持原样。
6. **组装报告**：拷贝截图到 `web/test-report/screenshots/`（加 prXX-/prXXm- 前缀），拷贝 `web/integration-report` 到 `pr-report/`（或 mobile-report/），手写 `index.html`。
7. **发布**：

```bash
# 先杀旧的 —— 9323 常被上个会话的 server 占着，serve 的还是已删除目录
pkill -f "http.server 9323"
cd web/test-report && setsid python3 -m http.server 9323 >/dev/null 2>&1 & disown
# 公网链接
curl -s "http://localhost:58596/api/port-mapping?port=9323" | python3 -c "import sys,json;print(json.load(sys.stdin)['url'])"
```

setsid + disown 让 server 活过当前会话。交付前校验 index.html、各截图、各子报告在 localhost:9323 与公网 URL 都返回 200。

## index.html 模板要点

- 标题 + 副信息行：分支（commit）、测试日期、环境（真实 Chromium + Go 后端 + SQLite 临时库，端口 14000）
- 「结论总览」卡片：每个测试项一行（测试项 / 结果 / 说明），通过标绿；环境性失败单独说明
- 黄色 note 卡片写环境性失败的根因，明确"与 PR 无关"
- 每个 PR 一节：回归点说明 → 步骤表（步骤 / 操作 / 结果，通过标绿）→ 截图 grid（缩略图 + 编号说明）
- 末尾「完整报告与原始产物」链接列表：pr-report/、（可选 mobile-report/）、full-report/、screenshots/
- 移动端验证单独小节：注明视口尺寸（如 390×844）、步骤表附实测坐标证据

## 浏览器实操写法的关键坑（实测踩过）

1. **新 context 继承 root 登录态**：`browser.newContext()` 会继承项目级 storageState，新页面直接是 root 已登录。要测普通用户真实登录必须先清状态再重新打开登录页：
   ```ts
   await page.goto(BASE_URL + "/sign-in");
   await page.evaluate(() => { try { localStorage.clear(); sessionStorage.clear(); } catch {} });
   await page.context().clearCookies();
   await page.goto(BASE_URL + "/sign-in");
   ```
   测管理员视角（后台操作）则直接利用继承的登录态。
2. **服务端校验必须带 Bearer**：`page.request` 或页面内裸 fetch 调管理接口（如 `/api/option/`）都会 401，浏览器自动带 cookie 不够。正确做法：spec 签名加 `apiClient` fixture，Node 侧
   `fetch(BASE_URL + "/api/option/", { headers: { Authorization: "Bearer " + apiClient.getToken(), "New-Api-User": "1" } })`。
3. **strict-mode 定位冲突**：`getByLabel` 可能同时命中输入框和说明按钮（如 "Confirmation code" 输入框 + "Copy confirmation code" 复制按钮），改用 `getByRole("textbox", { name: ... })` 收窄；同一抽屉里有多个下拉的 listbox 时，用输入框 `aria-controls` 属性里的 id 精确 scope。
4. **跑测试别用管道截输出**：`| tail -80` 会丢 console.log 的调试流量，完整重定向到 `/tmp/<tag>-run.log` 再看。
5. **shell 怪癖**：zsh 里 `echo ===X===` 会被当命令展开；含 `?` 的 URL 要加引号；Bash 工具的 cwd 在调用间保持，统一用绝对路径防止 "no such file or directory: web"。

## 与其他 skill 的关系

全量 e2e 的运行细节见 e2e-integration skill；本 skill 在其上叠加"定向回归 + 真实浏览器实操 + 截图 + 报告标准"。
