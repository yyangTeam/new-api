import { test, expect } from "../fixtures";

// 2026-12 合并 origin/main (430b2036f) 的设计点验证：
// 1. 插件路由准入重构（pkg/jsplugin/routing.go → pluginkit）后，fork 控制台页面
//    （/inviter-rebate、/image-gen）仍由宿主路由持有，未被插件路由遮蔽
// 2. 上游新功能：任务插件市场页、渠道插件类型（type 61）路由开关
// 3. fork 邀请返利 2.0：返利排行页与钱包返利区块
test.describe("合并设计点：插件路由保护与新功能", () => {
  test("01 - 邀请返利排行页未被插件路由劫持（保留命名空间）", async ({ page }) => {
    await test.step("打开邀请返利排行页", async () => {
      await page.goto("/inviter-rebate");
      await page.waitForLoadState("networkidle");
      await page.waitForTimeout(2000);
    });

    await test.step("验证页面由宿主控制台持有并渲染返利排行 UI", async () => {
      // 命中保留命名空间的请求必须是控制台页面本身，而不是插件路由或 404
      expect(page.url()).toMatch(/\/inviter-rebate/);
      const rankingsUI = page
        .locator("text=No Inviter Rebate Records Found")
        .or(page.locator('[aria-label="Ranking Metric"]'));
      await expect(rankingsUI.first()).toBeVisible({ timeout: 10_000 });
    });

    await test.step("截图", async () => {
      const screenshotBuffer = await page.screenshot({
        path: "integration-results/merge-01-inviter-rebate.png",
        fullPage: true,
      });
      await test
        .info()
        .attach("merge-01-inviter-rebate", { body: screenshotBuffer, contentType: "image/png" });
    });
  });

  test("02 - 钱包页返利区块（邀请返利 2.0）", async ({ page }) => {
    await test.step("打开钱包页", async () => {
      await page.goto("/wallet");
      await page.waitForLoadState("networkidle");
      await page.waitForTimeout(2000);
    });

    await test.step("验证返利总览区块渲染", async () => {
      expect(page.url()).toMatch(/\/wallet/);
      await expect(page.locator("text=Rebate Total").first()).toBeVisible({ timeout: 10_000 });
      await expect(page.locator("text=Rebated Invitees").first()).toBeVisible();
    });

    await test.step("截图", async () => {
      const screenshotBuffer = await page.screenshot({
        path: "integration-results/merge-02-wallet-rebate.png",
        fullPage: true,
      });
      await test
        .info()
        .attach("merge-02-wallet-rebate", { body: screenshotBuffer, contentType: "image/png" });
    });
  });

  test("03 - 任务插件市场页（上游新增插件管理界面）", async ({ page }) => {
    await test.step("打开任务插件页", async () => {
      await page.goto("/task-plugins");
      await page.waitForLoadState("networkidle");
      await page.waitForTimeout(2000);
    });

    await test.step("验证插件管理界面渲染", async () => {
      expect(page.url()).toMatch(/\/task-plugins/);
      await expect(page.getByText("Enable plugins").first()).toBeVisible({ timeout: 10_000 });
    });

    await test.step("截图", async () => {
      const screenshotBuffer = await page.screenshot({
        path: "integration-results/merge-03-task-plugins.png",
        fullPage: true,
      });
      await test
        .info()
        .attach("merge-03-task-plugins", { body: screenshotBuffer, contentType: "image/png" });
    });
  });

  test("04 - 图片生成页未被插件路由劫持（保留命名空间）", async ({ page }) => {
    await test.step("打开图片生成页", async () => {
      await page.goto("/image-gen");
      await page.waitForLoadState("networkidle");
      await page.waitForTimeout(2000);
    });

    await test.step("验证页面由宿主控制台持有", async () => {
      expect(page.url()).toMatch(/\/image-gen/);
    });

    await test.step("截图", async () => {
      const screenshotBuffer = await page.screenshot({
        path: "integration-results/merge-04-image-gen.png",
        fullPage: true,
      });
      await test
        .info()
        .attach("merge-04-image-gen", { body: screenshotBuffer, contentType: "image/png" });
    });
  });

  test("05 - 渠道可绑定已安装任务插件（上游插件渠道路由）", async ({ page }) => {
    await test.step("打开渠道列表页", async () => {
      await page.goto("/channels");
      await page.waitForLoadState("networkidle");
      await page.waitForTimeout(2000);
    });

    await test.step("打开创建渠道抽屉", async () => {
      await expect(page.getByRole("button", { name: /Create Channel/ }).first()).toBeVisible({
        timeout: 10_000,
      });
      await page.getByRole("button", { name: /Create Channel/ }).first().click();
      await page.waitForTimeout(1500);
    });

    await test.step("提供商选择器搜索到可绑定的任务插件（type 61 绑定入口）", async () => {
      // 新建渠道时抽屉默认停留在提供商/插件选择器视图（choosingProvider=true）。
      // type-61 渠道不再是一个固定的"Task Plugin"类型选项：选择器枚举已安装的
      // 任务插件（/api/task_plugin_options 过滤 task/provider），预置的 Kling
      // 插件可被搜索到，选中即创建绑定该插件的插件渠道。
      const search = page.getByPlaceholder(
        "Search providers, plugins, or type numbers",
      );
      await expect(search).toBeVisible({ timeout: 10_000 });
      await search.fill("kling");
      await page.waitForTimeout(800);
      // 建议列表出现 Kling 插件项（含图标、说明、key 和模型数），选中即绑定。
      await expect(
        page.getByRole("option", { name: /Kling/ }).first(),
      ).toBeVisible({ timeout: 10_000 });
    });

    await test.step("截图", async () => {
      const screenshotBuffer = await page.screenshot({
        path: "integration-results/merge-05-channel-plugin-type.png",
        fullPage: true,
      });
      await test
        .info()
        .attach("merge-05-channel-plugin-type", {
          body: screenshotBuffer,
          contentType: "image/png",
        });
    });
  });
});
