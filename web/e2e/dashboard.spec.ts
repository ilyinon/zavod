import { expect, test } from "@playwright/test";

test("real controller, plan approval, graph and verified local result", async ({
  page,
}) => {
  const errors: string[] = [];
  page.on("pageerror", (error) => errors.push(error.message));
  await page.goto("/#project/archive");
  await expect(
    page.getByRole("heading", { name: "BROWSER-1", exact: true }),
  ).toBeVisible();
  await expect(
    page.getByRole("button", { name: "Одобрить план", exact: true }),
  ).toBeVisible();
  const detailsToggle = page.getByRole("button", { name: "Детали", exact: true });
  await expect(detailsToggle).toHaveAttribute("aria-expanded", "false");
  const modeToggle = page.getByRole("button", { name: "Режим ревью · Строгий" });
  await expect(modeToggle).toBeHidden();
  await detailsToggle.click();
  await expect(detailsToggle).toHaveAttribute("aria-expanded", "true");
  const metrics = page.getByText(/Статистика агентов · попыток/);
  await expect(metrics).toContainText("вход 50 · выход 50");
  await metrics.click();
  await expect(page.getByRole("table", { name: "Статистика агентов по ролям" })).toBeVisible();
  await metrics.click();
  await modeToggle.click();
  const mode = page.getByRole("dialog");
  await mode.getByRole("combobox", { name: "Режим ревью" }).selectOption("standard");
  await mode.getByRole("button", { name: "Сохранить режим" }).click();
  await expect(page.getByRole("button", { name: "Режим ревью · Стандартный" })).toBeVisible();
  await detailsToggle.click();
  await page.getByRole("tab", { name: "План", exact: true }).click();
  await expect(
    page.getByText("Добавить implemented.txt и проверить его содержимое.", {
      exact: true,
    }),
  ).toBeVisible();
  await page
    .getByRole("button", { name: "Одобрить план", exact: true })
    .click();
  const dialog = page.getByRole("dialog");
  await expect(dialog).toBeVisible();
  await dialog
    .getByRole("button", { name: "Одобрить план", exact: true })
    .click();
  await expect(dialog).not.toBeVisible();
  await expect(
    page.locator(".heading-row").getByText("Проверено локально"),
  ).toBeVisible();
  await detailsToggle.click();
  await metrics.click();
  await expect(page.getByText(/Раунды ревью плана 1 · кода 1 · Файлов 1 · \+1 −0/)).toBeVisible();
  await metrics.click();
  await detailsToggle.click();
  await page.getByRole("tab", { name: "Ревью", exact: true }).click();
  await expect(page.locator("tbody tr")).toHaveCount(8);
  await page.getByRole("tab", { name: "Логи", exact: true }).click();
  const logs = page.getByLabel("Вывод работы");
  const logSelect = page.getByRole("combobox", { name: "Работа" });
  await expect(logSelect.locator("option:checked")).toHaveText(/^Черновик описания MR/);
  await expect(logs).toContainText("результат не подтверждён");
  const trace = logSelect.getByRole("option", { name: /^Скиллы · Автор/ });
  await logSelect.selectOption({ label: (await trace.innerText()).trim() });
  await expect(logs).toContainText("ponytail");
  await page.getByRole("tab", { name: "Граф", exact: true }).click();
  await expect(page.getByLabel("Лимиты запуска, использовано из лимита")).toBeVisible();
  const stages = page.getByRole("list", { name: "Этапы запуска" });
  await expect(page.getByRole("heading", { name: "Этапы запуска" })).toHaveCount(0);
  await expect(stages.getByRole("button")).toHaveCount(9);
  await stages.getByRole("button", { name: "Подготовка Завершено", exact: true }).click();
  const preparation = page.getByRole("region", { name: "Содержимое этапа" });
  await expect(preparation.getByRole("heading", { name: "Рабочая копия", exact: true })).toBeVisible();
  await expect(preparation.getByText("Базовый коммит", { exact: true })).toBeVisible();
  await expect(preparation.getByText("Профиль запуска", { exact: true })).toBeVisible();
  await expect(preparation.getByText("Правила репозитория", { exact: true })).toBeVisible();
  await preparation.getByText("Текст задачи", { exact: true }).click();
  await expect(preparation.locator("pre.document")).toHaveText("Добавить implemented.txt");
  const details = page.getByRole("complementary", { name: "Детали узла" });
  await stages.getByRole("button", { name: "План Завершено", exact: true }).click();
  await page.getByRole("button", { name: /^План для реализации .*Раунд ревью 1 .*Ревью пройдено$/ }).click();
  await expect(details.getByRole("heading", { name: "План для реализации" })).toBeVisible();
  await details.getByText("План этой работы", { exact: true }).click();
  await expect(details.locator("pre.document:visible")).toHaveText("Добавить implemented.txt и проверить его содержимое.");
  await stages.getByRole("button", { name: "Реализация Завершено" }).click();
  await page.getByRole("button", { name: /^test: implement task Реализовано Автор · Раунд 1/ }).click();
  await expect(details.getByRole("heading", { name: "test: implement task" })).toBeVisible();
  await expect(details.getByText("Реализовано", { exact: true })).toBeVisible();
  await stages.getByRole("button", { name: "Проверки Завершено", exact: true }).click();
  const checks = page.getByRole("region", { name: "Содержимое этапа" });
  await expect(checks.getByText("Проверки сохранённого коммита пройдены", { exact: true })).toBeVisible();
  await expect(checks.getByText("Пройдена", { exact: true })).toBeVisible();
  await expect(checks.getByText(/Код выхода 0/)).toBeVisible();
  await checks.getByLabel("Вывод команды sh -c test -f implemented.txt").click();
  await expect(checks.locator("pre.document")).toHaveText("Вывод пуст.");
  await stages.getByRole("button", { name: "Ревью кода Завершено" }).click();
  await expect(details.getByRole("region", { name: "Ход ревью" })).toBeVisible();
  await expect(details.getByText("Получено 4 из 4 отчётов")).toBeVisible();
  await page.getByRole("button", { name: /^Проверка корректности кода .*Завершено$/ }).click();
  await expect(details.getByRole("heading", { name: "Проверка корректности кода" })).toBeVisible();
  await expect(details.getByRole("heading", { name: "Результат ревьюера" })).toBeVisible();
  await details.getByText("Покрытие ревью · 3").click();
  await expect(details.getByText("head/implemented.txt:1").first()).toBeVisible();
  await expect(details.getByText("Ответ модели")).toBeVisible();
  await expect(details.getByText("Попытки модели")).toBeVisible();
  await details.getByRole("button", { name: "Открыть лог" }).click();
  await expect(page.getByRole("combobox", { name: "Работа" }).locator("option:checked")).toHaveText(/^Корректность · /);
  await page.getByRole("tab", { name: "Граф", exact: true }).click();
  await stages.getByRole("button", { name: "Ревью кода Завершено" }).click();
  await page.getByRole("button", { name: "К текущему этапу" }).click();
  await expect(stages.locator('[aria-current="step"]')).toHaveAttribute("aria-pressed", "true");
  await page.getByRole("tab", { name: "История", exact: true }).click();
  const round = page.locator(".history-round").filter({ has: page.getByRole("heading", { name: "Раунд 1", exact: true }) });
  await expect(round.getByText("test: implement task", { exact: true })).toBeVisible();
  await expect(round.getByText("Реализовано", { exact: true })).toBeVisible();
  await expect(round.getByText("Принято", { exact: true })).toBeVisible();
  await expect(page.getByText("control.applied", { exact: true })).toHaveCount(0);
  await page.getByText("Технический журнал", { exact: true }).click();
  await expect(page.getByText("control.applied", { exact: true }).first()).toBeVisible();
  await round.getByRole("button", { name: /^Срез #/ }).click();
  await expect(page.getByText(/Исторический срез №/)).toBeVisible();
  await page.getByRole("button", { name: "К текущему состоянию" }).click();
  await expect(page.getByText(/Исторический срез №/)).toHaveCount(0);
  expect(errors).toEqual([]);
});

test("local HTTP blocks cross-origin mutations", async ({ request }) => {
  const response = await request.post("/api/v1/runs", {
    headers: { Origin: "https://foreign.example" },
    data: {},
  });
  expect(response.status()).toBe(403);
});


test("long review findings stay collapsed and readable on a narrow screen", async ({ page }) => {
  await page.setViewportSize({ width: 390, height: 844 });
  const title = "JSON-ответ с ошибкой может быть принят за пустой список прав и скрыть причину отказа в доступе";
  const finding = {
    id: "fixture-finding",
    title,
    severity: "major",
    location: "internal/adapter/teamcity/adapter.go:245",
    scenario: "Сервис получает ошибку в теле ответа.",
    impact: "Причина отказа теряется.",
    evidence: "Проверено на фикстуре.",
    suggested_fix: "Проверить форму ответа.",
  };
  await page.route("**/api/v1/projects/archive/snapshot", async (route) => {
    const response = await route.fetch();
    const snapshot = await response.json();
    snapshot.runs[0].findings = [finding];
    snapshot.runs[0].decisions = [{ finding_id: finding.id, verdict: "confirmed", evidence: "Проверка арбитра." }];
    await route.fulfill({ response, json: snapshot });
  });
  await page.route("**/api/v1/runs/*/graph", async (route) => {
    const response = await route.fetch();
    const graph = await response.json();
    const stage = graph.nodes.find((node: { kind: string; status: string }) =>
      node.kind === "stage" && !["succeeded", "pending"].includes(node.status),
    ).id;
    graph.nodes.push({
      id: finding.id, kind: "finding", stage, label: title,
      status: "major", finding_id: finding.id, artifact_ids: [],
    }, {
      id: "fixture-decision", kind: "decision", stage, label: "confirmed",
      status: "confirmed", finding_id: finding.id, artifact_ids: [],
    });
    await route.fulfill({ response, json: graph });
  });
  await page.goto("/#project/archive");
  const runNavigation = page.getByRole("button", { name: /^Запуски/ });
  await expect(runNavigation).toHaveAttribute("aria-expanded", "false");
  await runNavigation.click();
  await expect(page.getByRole("searchbox", {name:"Поиск по задачам"})).toBeVisible();
  await runNavigation.click();
  await expect(page.getByRole("searchbox", {name:"Поиск по задачам"})).toBeHidden();
  const findings = page.locator(".findings-group");
  await expect(findings.locator("summary")).toBeVisible();
  const item = findings.getByRole("button", { name: new RegExp(title) });
  await expect(item).toBeHidden();
  await findings.locator("summary").click();
  await item.click();
  const details = page.getByRole("complementary", { name: "Детали узла" });
  await expect(details.getByRole("heading", { name: title, exact: true })).toBeVisible();
  await expect(details.getByText("Проверка арбитра.")).toBeVisible();
  const horizontalOverflow = await page.evaluate(() =>
    document.documentElement.scrollWidth > window.innerWidth,
  );
  expect(horizontalOverflow).toBe(false);
});

test("active work shows its objective and follows new tool events", async ({ page }) => {
  const job = {
    id: "activity-author",
    role: "author",
    kind: "implement",
    target: "fixture",
    round: 3,
    status: "running",
    attempts: 1,
    attempt_limit: 3,
    started_at: new Date().toISOString(),
  };
  await page.route("**/api/v1/projects/archive/snapshot", async (route) => {
    const response = await route.fetch();
    const snapshot = await response.json();
    Object.assign(snapshot.runs[0], {
      phase: "implement",
      status: "running",
      stop: null,
      feedback: JSON.stringify({ findings: [{ id: "fixture", title: "Сохранить детали ошибки" }] }),
    });
    await route.fulfill({ response, json: snapshot });
  });
  await page.route("**/api/v1/runs/*/graph", async (route) => {
    const response = await route.fetch();
    const graph = await response.json();
    const index = graph.nodes.findIndex((node: { id: string }) => node.id === "implement");
    graph.nodes.forEach((node: { kind: string; status: string }, i: number) => {
      if (node.kind === "stage") node.status = i < index ? "succeeded" : i === index ? "running" : "pending";
    });
    graph.nodes.push({ ...job, kind: "job", stage: "implement", label: "author", job_id: job.id });
    await route.fulfill({ response, json: graph });
  });
  await page.route("**/api/v1/runs/*/jobs", (route) => route.fulfill({ json: [job] }));
  let finished = false;
  await page.route("**/jobs/activity-author/log", (route) => {
    const command = { id: "test", type: "command_execution", command: "go test ./..." };
    const event = finished
      ? { type: "item.completed", item: { ...command, status: "completed", exit_code: 0 } }
      : { type: "item.started", item: { ...command, status: "in_progress" } };
    return route.fulfill({ json: { content: JSON.stringify(event), size: 1, updated_at: new Date().toISOString() } });
  });
  await page.goto("/#project/archive");
  const current = page.locator(".run-current");
  await expect(current.getByText("Реализация", { exact: true })).toBeVisible();
  await expect(current.getByRole("button", { name: /Реализация/ })).toHaveCount(0);
  const author = page.getByRole("button", { name: /^Исправление замечаний ревью Сохранить детали ошибки Автор · Раунд 3/ });
  await expect(author).toBeVisible();
  await expect(page.getByRole("heading", { name: "Исправление замечаний ревью" })).toBeVisible();
  const details = page.getByRole("region", { name: "Активность работы" });
  await expect(details.getByText("Сохранить детали ошибки")).toBeVisible();
  await expect(details.getByText("Выполняется команда", { exact: true })).toBeVisible();
  await expect(details.getByText("go test ./...", { exact: true })).toBeVisible();
  finished = true;
  await expect(details.getByText("Команда завершилась", { exact: true })).toBeVisible();
  await expect(details.getByText("Выполняется команда", { exact: true })).toHaveCount(0);
});

test("budget stop links to the finding that sent the run back", async ({ page }) => {
  const finding = {
    id: "blocking-finding", title: "Сохранить исходную причину ошибки",
    severity: "minor", origin: "introduced", reviewer: "review_correctness",
    location: "adapter.go:20", scenario: "Причина теряется.",
  };
  await page.route("**/api/v1/projects/archive/snapshot", async (route) => {
    const response = await route.fetch();
    const snapshot = await response.json();
    const run = snapshot.runs[0];
    Object.assign(run, {
      phase: "implement", status: "attention_required",
      stop: {
        category: "budget_exhausted", budget: "code_rounds", message: "Исчерпан бюджет code_rounds",
        review_source: { stage: "code_review", round: 3, mode: "strict" },
      },
      feedback: JSON.stringify({ findings: [finding] }),
      findings: [finding],
      decisions: [{ finding_id: finding.id, verdict: "minor", evidence: "Арбитр подтвердил." }],
    });
    run.budgets.code_rounds = { consumed: 3, limit: 3 };
    await route.fulfill({ response, json: snapshot });
  });
  await page.route("**/api/v1/runs/*/graph", async (route) => {
    const response = await route.fetch();
    const graph = await response.json();
    graph.nodes.push({
      id: finding.id, kind: "finding", stage: "implement",
      label: finding.title, status: "major", finding_id: finding.id, artifact_ids: [],
    });
    await route.fulfill({ response, json: graph });
  });
  await page.goto("/#project/archive");
  await expect(page.getByRole("heading", { name: "Лимит исчерпан · Ревью кода" })).toBeVisible();
  await expect(page.getByText(/Раунд исправлений 4 не начался/)).toBeVisible();
  const reason = page.getByRole("region", { name: "Причина доработки" });
  await expect(reason.getByText("Ревью кода · раунд 3")).toBeVisible();
  await reason.getByText("Замечания к исправлению · 1").click();
  await reason.getByRole("button", { name: finding.title }).click();
  const details = page.getByRole("complementary", { name: "Детали узла" });
  await expect(details.getByRole("heading", { name: finding.title })).toBeVisible();
  await expect(details.getByText("Арбитр подтвердил.")).toBeVisible();
});

test("exhausted budgets show live totals and submit together", async ({ page }) => {
  await page.setViewportSize({ width: 390, height: 844 });
  const job = {
    id: "blocked-review",
    role: "review_correctness",
    kind: "code_review",
    target: "fixture",
    round: 1,
    status: "failed",
    attempts: 3,
    attempt_limit: 3,
  };
  await page.route("**/api/v1/projects/archive/snapshot", async (route) => {
    const response = await route.fetch();
    const snapshot = await response.json();
    Object.assign(snapshot.runs[0], {
      phase: "code_review",
      status: "attention_required",
      stop: { category: "budget_exhausted", budget: "provider_attempts", job_id: job.id },
      allowed_actions: ["extend"],
      budgets: {
        plan_rounds: { consumed: 5, limit: 5 },
        check_cycles: { consumed: 7, limit: 7 },
        code_rounds: { consumed: 7, limit: 7 },
      },
    });
    await route.fulfill({ response, json: snapshot });
  });
  await page.route("**/api/v1/runs/*/jobs", (route) => route.fulfill({
    json: [
      job,
      { ...job, id: "blocked-compatibility", role: "review_compatibility" },
      { ...job, id: "verified", role: "review_minimalism", status: "succeeded" },
      { ...job, id: "older", role: "review_consistency", round: 0 },
    ],
  }));
  const submitted: unknown[] = [];
  await page.route("**/api/v1/runs/*/actions", async (route) => {
    submitted.push(route.request().postDataJSON());
    await route.fulfill({ json: { accepted: true } });
  });
  await page.goto("/#project/archive");
  await page.getByRole("button", { name: "Расширить бюджет", exact: true }).click();
  const dialog = page.getByRole("dialog", { name: "Расширить бюджет" });
  await expect(dialog.getByRole("group")).toHaveCount(5);
  await expect(dialog.getByRole("combobox")).toHaveCount(0);
  await expect(dialog.getByText("Текущий лимит", { exact: true })).toHaveCount(5);
  await expect(dialog.getByLabel("Новый лимит · План")).toHaveText("7");
  await dialog.getByRole("spinbutton", { name: "Добавить · План", exact: true }).fill("0");
  await expect(dialog.getByLabel("Новый лимит · План")).toHaveText("5");
  await dialog.getByRole("spinbutton", { name: "Добавить · Проверки", exact: true }).fill("4");
  await expect(dialog.getByLabel("Новый лимит · Проверки")).toHaveText("11");
  const attempts = dialog.getByRole("group", { name: "Попытки модели · Корректность" });
  await expect(attempts.getByText("Остановил запуск")).toBeVisible();
  const addAttempts = attempts.getByRole("spinbutton");
  const submit = dialog.getByRole("button", { name: "Применить и продолжить" });
  await addAttempts.fill("0");
  await expect(submit).toBeDisabled();
  await addAttempts.fill("3");
  await expect(attempts.getByLabel("Новый лимит · Попытки модели · Корректность")).toHaveText("6");
  await expect(dialog.getByLabel("Причина")).toHaveCount(0);
  expect(await dialog.evaluate((element) => element.scrollWidth <= element.clientWidth)).toBe(true);
  await submit.click();
  await expect(dialog).not.toBeVisible();
  expect(submitted).toEqual([
    expect.objectContaining({
      action: "extend",
      params: {
        extensions: [
          { budget: "check_cycles", add: 4 },
          { budget: "code_rounds", add: 2 },
          { budget: "provider_attempts", add: 3, job_id: job.id },
          { budget: "provider_attempts", add: 2, job_id: "blocked-compatibility" },
        ],
      },
    }),
  ]);
});

test("configure a project without a task or a launch", async ({page}) => {
  await page.goto("/");
  await page.getByRole("button", {name:"Создать проект"}).click();
  const form = page.getByRole("dialog");
  await expect(form.getByLabel("Ключ задачи")).toHaveCount(0);
  await expect(form.getByRole("button", {name:"Запустить"})).toHaveCount(0);
  await form.getByLabel("Название проекта").fill("Backend");
  await form.getByRole("button", {name:/Project/}).click();
  await expect(form.getByLabel("Профиль проекта с Jira")).toBeVisible();
  await form.getByRole("button", {name:/Workspace/}).click();
  await expect(form.getByLabel("Репозиторий", {exact:true})).toHaveCount(0);
  await expect(form.getByLabel("Манифест Workspace")).toBeVisible();
  await expect(form.getByLabel(/Разрешить публикацию/)).toHaveCount(0);
  await form.getByRole("button", {name:/Local/}).click();
  await expect(form.getByLabel("Название проекта")).toHaveValue("Backend");
  await expect(form.getByLabel("Базовая ветка")).toHaveValue("HEAD");
});

test("workspace graph shows dependencies, the plan and CI for each MR", async ({page})=>{
  await page.route("**/api/v1/projects/archive/snapshot", async route => {
    const response = await route.fetch();
    const snapshot = await response.json();
    const base = snapshot.runs[0];
    const plan = "1. api — Добавить version в GET /health\n2. worker — Проверить версию при старте (после api)\n3. web — Показать версию в панели (после api)";
    snapshot.runs = ["api", "worker", "web"].map((name, i) => ({
      ...base, id: i ? name : base.id, key: "OPS-142", batch_id: "group",
      member: { name, depends_on: i ? ["api"] : [] },
      status: i === 2 ? "queued" : "workspace_ci",
      candidate_sha: ["bb4d6912", "765cf927", "9f36b8ec"][i],
      phase: "await_ci", stop: null, allowed_actions: [],
      publication: {mr_url:"https://gitlab.example.org/"+name+"/-/merge_requests/12", mr_iid:12, status:i===2?"running":"success"},
    }));
    snapshot.batches = [{
      id:"group", title:"OPS-142", revision:1, paused:false, parallelism:2,
      run_ids:[base.id, "worker", "web"], workspace:{key:"OPS-142",status:"publishing",plan},
    }];
    await route.fulfill({ response, json: snapshot });
  });
  await page.goto("/#project/archive");
  const group = page.getByRole("region", { name:"Граф Workspace" });
  await group.getByText("Общий план и проверки").click();
  await expect(group.getByText("После api", {exact: true})).toHaveCount(2);
  await expect(group.getByText(/Показать версию/)).toBeVisible();
  await expect(group.getByRole("link", {name:/CI running/})).toHaveAttribute("href","https://gitlab.example.org/web/-/merge_requests/12");
  await page.setViewportSize({width:390,height:844});
  await expect(group.getByRole("button",{name:/web/})).toBeVisible();
  expect(await page.evaluate(()=>document.body.scrollWidth)).toBeLessThanOrEqual(390);
});

test("start a saved task and return to its plan through the project list", async ({page}) => {
  const {runs} = await (await page.request.get("/api/v1/snapshot")).json();
  const {repo, profile} = runs[0];
  await page.goto("/");
  await page.getByRole("button", {name:"Создать проект"}).click();
  const form = page.getByRole("dialog");
  await form.getByLabel("Название проекта").fill("Plan approval");
  await form.getByLabel("Репозиторий", {exact:true}).fill(repo);
  await form.locator("summary").click();
  await form.getByLabel("Файл профиля JSON").setInputFiles({
    name:"fixture.json", mimeType:"application/json", buffer: Buffer.from(JSON.stringify(profile)),
  });
  await form.getByRole("button", {name:"Сохранить проект"}).click();
  await page.getByRole("button", {name:"Создать первую задачу"}).click();
  await form.getByLabel("Ключ задачи").fill("PLAN-2");
  await form.getByLabel("Описание задачи").fill("Добавить implemented.txt");
  await form.getByRole("button", {name:"Создать задачу"}).click();
  await expect(page.getByLabel(/Разрешить публикацию/)).not.toBeChecked();
  await page.getByRole("button", {name:"Запустить", exact:true}).click();
  await expect(page.getByRole("heading", {name:"PLAN-2",exact:true})).toBeVisible();
  await page.getByRole("link", {name:"Все проекты"}).click();
  await page.getByRole("link", {name:/Plan approval/}).click();
  await expect(page.getByRole("button", {name:"Одобрить план",exact:true})).toBeVisible({timeout:15000});
  await expect(page.getByText("BROWSER-1", {exact:true})).toHaveCount(0);
});

test("project drafts persist without starting agents and use the active model only on start", async ({page}) => {
  const allRuns = async () => (await (await page.request.get("/api/v1/snapshot")).json()).runs;
  const before = await allRuns();
  await page.goto("/");
  await expect(page.getByRole("heading", {name:"Проекты", exact:true})).toBeVisible();
  await expect(page.getByText("BROWSER-1", {exact:true})).toHaveCount(0);
  await page.getByRole("button", {name:"Создать проект"}).click();
  const form = page.getByRole("dialog");
  await form.getByLabel("Название проекта").fill("Demo project");
  await form.getByLabel("Репозиторий", {exact:true}).fill(before[0].repo);
  await form.getByRole("button", {name:"Сохранить проект"}).click();
  await expect(page.getByText("Пока нет задач")).toBeVisible();
  await page.getByRole("button",{name:"Новая задача"}).click();
  await form.getByLabel("Ключ задачи").fill("MODEL-1");
  await form.getByLabel("Описание задачи").fill("Keep the draft");
  await form.getByRole("button",{name:"Создать задачу"}).click();
  const run = page.locator(".task-draft");
  await expect(run.getByRole("heading",{name:"MODEL-1"})).toBeVisible();
  await page.reload();
  await expect(run.getByText("Keep the draft")).toBeVisible();
  await expect(page.getByText("BROWSER-1", {exact:true})).toHaveCount(0);
  expect(await allRuns()).toHaveLength(before.length);
  await expect(run.getByRole("combobox", {name:"Режим ревью"})).toHaveValue("strict");
  await expect(run.getByRole("button",{name:"Запустить"})).toBeDisabled();
  await run.getByRole("button", {name:"Подключить модель"}).click();
  const settings = page.getByRole("dialog", {name:"Настройки моделей"});
  await expect(settings.getByText("codex login")).toBeVisible();
  await settings.getByRole("button", {name:/Локальная модель/}).click();
  await page.route("**/api/v1/settings/models/discover", route => route.fulfill({json:["qwen-local","another"]}));
  await settings.getByRole("button", {name:"Загрузить список"}).click();
  await expect(settings.getByLabel("ID модели")).toHaveValue("qwen-local");
  await settings.getByRole("button", {name:"Сохранить и включить"}).click();
  await expect(settings).toBeHidden();
  await expect(run.getByText("Keep the draft")).toBeVisible();
  const picker = run.getByRole("combobox", {name:"Модель",exact:true});
  await expect(picker.locator("option:checked")).toContainText("qwen-local");
  const id = await picker.inputValue();
  expect(id).toHaveLength(64);
  await page.route("**/api/v1/projects/*/tasks/*/start", route => route.fulfill({status:400,json:{message:"fixture"}}));
  const request = page.waitForRequest("**/api/v1/projects/*/tasks/*/start");
  await run.getByRole("button", {name:"Запустить", exact:true}).click();
  const input = (await request).postDataJSON();
  expect(input).toMatchObject({saved_model_id:id,review_mode:"strict",publish:false});
  expect(input).not.toHaveProperty("profile");
  await page.reload();
  await page.getByRole("button", {name:"Настройки моделей"}).click();
  await settings.getByRole("button", {name:/Локальная модель/}).click();
  await settings.getByLabel("ID модели").fill("second");
  await settings.getByRole("button", {name:"Сохранить и включить"}).click();
  await expect(settings.locator(".saved-model").filter({hasText:"second"})).toContainText("Активна");
  await settings.getByRole("button", {name:"Закрыть"}).click();
  // Keep the open draft pinned, then pick up the new default on reopen.
  await expect(picker.locator("option:checked")).toContainText("qwen-local");
  await page.getByRole("link", {name:"Все проекты"}).click();
  await page.getByRole("link", {name:/Demo project/}).click();
  await expect(picker.locator("option:checked")).toContainText("second");
  await picker.selectOption(id);
  await expect(picker.locator("option:checked")).toContainText("qwen-local");
  await run.getByRole("button", {name:"Настроить"}).click();
  await settings.getByRole("button", {name:/Удалить second/}).click();
  await settings.getByRole("button", {name:/Удалить qwen-local/}).click();
  await expect(settings.locator(".saved-model")).toHaveCount(0);
  await settings.getByRole("button",{name:"Закрыть"}).click();
  await expect(run.getByRole("button",{name:"Запустить"})).toBeDisabled();
  await page.setViewportSize({width:375,height:810});
  await expect(page.getByRole("button",{name:/^Задачи/})).toBeVisible();
  expect(await page.evaluate(()=>document.documentElement.scrollWidth)).toBeLessThanOrEqual(375);
});
