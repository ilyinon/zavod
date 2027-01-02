import React, { lazy, Suspense, useEffect, useRef, useState } from "react";
import { createRoot } from "react-dom/client";
import {
  QueryClient,
  QueryClientProvider,
  useMutation,
  useQuery,
  useQueryClient,
} from "@tanstack/react-query";
import { useVirtualizer } from "@tanstack/react-virtual";
import {
  acceptSequence,
  api,
  APIError,
  label,
  type Artifact,
  type ArtifactPage,
  type Batch,
  type Event,
  type GraphNode,
  type Job,
  type Profile,
  type ReviewMode,
  type Run,
  type Snapshot,
} from "./api";
import { AgentMetrics } from "./AgentMetrics";
import { Badge } from "./Badge";
import { ArtifactView } from "./ArtifactView";
import { Icon, type IconName } from "./Icon";
import { History } from "./History";
import { CurrentStageDetails, describeWork, JobActivity, ReviewJobReport, ReviewProgress, type ReviewRound } from "./WorkDetails";
import { reviewBeforeStop } from "./reviewFeedback";
import { ModelPicker, ModelSettings, useModels } from "./ModelSettings";
import "./style.css";

const GraphView = lazy(() => import("./GraphView"));
const queryClient = new QueryClient({
  defaultOptions: { queries: { retry: 1, refetchOnWindowFocus: false } },
});
const actionLabels: Record<string, string> = {
  resume: "Продолжить",
  cancel: "Остановить",
  answer: "Уточнить задачу",
  check_changes: "Проверить изменения",
  set_review_mode: "Режим ревью",
  approve_plan: "Одобрить план",
  extend: "Расширить бюджет",
  publish: "Опубликовать",
  refresh_remote: "Обновить GitLab",
  revalidate: "Повторить проверки и ревью",
  re_review: "Повторить ревью кода",
  feedback: "Обработать замечания MR",
  accept: "Подтвердить критерий",
};
function actionName(run: Run, action: string) {
  if (run.member && action === "cancel") return "Остановить весь Workspace";
  if (run.member && action === "resume" && run.status === "cancelled") return "Продолжить Workspace";
  if(run.profile.github && action==="feedback") return "Обработать замечания PR";
  if(run.profile.github && action==="refresh_remote") return "Обновить GitHub";
  return actionLabels[action] ?? action;
}
const budgetLabels: Record<string, string> = {
  wall_seconds: "Общее время, с",
  active_seconds: "Активное время, с",
  ci_repairs: "Исправления CI",
  cost_cents: "Стоимость, центы США",
  plan_rounds: "План",
  code_rounds: "Ревью кода",
  check_cycles: "Проверки",
  provider_attempts: "Попытки модели",
};
const runBudgetKeys = ["plan_rounds", "check_cycles", "code_rounds", "wall_seconds", "active_seconds", "ci_repairs", "cost_cents"];
const tabs = [
  "Граф",
  "План",
  "Ревью",
  "Логи",
  "Публикация",
  "История",
] as const;
type Tab = (typeof tabs)[number];
const tabIcons: Record<Tab, IconName> = {
  Граф: "layers",
  План: "plan",
  Ревью: "review",
  Логи: "logs",
  Публикация: "publish",
  История: "history",
};

const reviewModeLabels: Record<ReviewMode, string> = {
  strict: "Строгий",
  standard: "Стандартный",
};

function ReviewModeField({ initial = "strict" }: { initial?: ReviewMode }) {
  return (
    <label>
      Режим ревью
      <select name="review_mode" defaultValue={initial}>
        <option value="strict">Строгий · закрывать все подтверждённые замечания</option>
        <option value="standard">Стандартный · закрывать существенные замечания</option>
      </select>
    </label>
  );
}

function RunStop({ run, onNode }: { run: Run; onNode: (id: string) => void }) {
  const jobId = run.stop?.job_id;
  const jobs = useQuery({
    queryKey: ["jobs", run.id],
    queryFn: () => api<Job[]>(`/runs/${run.id}/jobs`),
    enabled: Boolean(jobId),
  });
  const stop = run.stop;
  if (!stop) return null;
  const job = jobs.data?.find((candidate) => candidate.id === jobId);
  const review = reviewBeforeStop(run);
  const budget = stop.budget ? run.budgets[stop.budget] : undefined;
  const budgetLabel = stop.budget ? budgetLabels[stop.budget] : undefined;
  const nextCycle = stop.budget === "code_rounds" && run.phase === "implement" && budget
    ? `Раунд исправлений ${budget.consumed + 1} не начался.`
    : "Следующий цикл не начался.";
  const title = stop.category === "budget_exhausted" && budgetLabel
    ? `Лимит исчерпан · ${budgetLabel}`
    : label(stop.category);
  return (
    <div className="stop" aria-live="polite">
      <span className="stop-icon"><Icon name="alert" size={20} /></span>
      <div className="stop-body">
        <h3>{title}</h3>
        <p>{budget ? `Использовано ${budget.consumed} из ${budget.limit}. ${nextCycle}` : stop.message}</p>
        {review && (
          <section className="stop-review" aria-label="Причина доработки">
            <div className="stop-review-context">
              <strong>{review.stage ? label(review.stage) : "Последнее ревью"}{review.round ? ` · раунд ${review.round}` : ""}</strong>
              {run.gates.checks?.sha === run.candidate_sha && (
                <span><Icon name="check" size={14} /> Проверки этого коммита пройдены</span>
              )}
            </div>
            <details>
              <summary>Замечания к исправлению · {review.findings.length}</summary>
              <ul>
                {review.findings.map((finding) => (
                  <li key={finding.id}>
                    <button onClick={() => onNode(finding.id)}>
                      <span>
                        {finding.title}
                        <small>{[label(finding.reviewer), finding.location].filter(Boolean).join(" · ")}</small>
                      </span>
                      <Icon name="arrow" size={14} />
                    </button>
                  </li>
                ))}
              </ul>
            </details>
          </section>
        )}
        {job && (
          <div className="stop-job">
            <p>{label(job.kind)} · {label(job.role)}{job.round ? ` · раунд ${job.round}` : ""} · попытки {job.attempts} из {job.attempt_limit}</p>
            {job.error && <p>{job.error}</p>}
            <button className="quiet-button" onClick={() => onNode(job.id)}>Открыть работу <Icon name="arrow" size={14} /></button>
          </div>
        )}
      </div>
    </div>
  );
}

function RunOverview({ run, onAction, onNode }: {
  run: Run;
  onAction: (action: string) => void;
  onNode: (id: string) => void;
}) {
  const [showDetails, setShowDetails] = useState(false);
  const isComplete = ["verified_local", "delivered", "already_fixed"].includes(run.status);
  const availableActions = run.allowed_actions.filter((action) => action !== "cancel" && action !== "set_review_mode");
  const modeLabel = reviewModeLabels[run.review_mode ?? "standard"];

  return (
    <section className="run-overview" aria-label="Состояние запуска">
      <div className="heading-row">
        <div className="run-heading">
          <h1>{run.key}{run.member && " · " + run.member.name}</h1>
          <span className="repository-name" title={run.repo}>{run.repo.split("/").at(-1)}</span>
        </div>
        <div className="run-current">
          <Badge status={run.status} />
          {!isComplete && <span className="run-stage">{label(run.phase)}</span>}
          {run.status === "delivered" && run.publication?.mr_url && (
            <a href={run.publication.mr_url} target="_blank" rel="noreferrer">{run.profile.github ? "PR #" : "MR !"}{run.publication.mr_iid} ↗</a>
          )}
          {run.allowed_actions.includes("cancel") && (
            <button className="run-control" onClick={() => onAction("cancel")}><Icon name="stop" size={15} /> {actionName(run, "cancel")}</button>
          )}
        </div>
      </div>
      <div className="budget-strip">
        <dl className="budgets" aria-label="Лимиты запуска, использовано из лимита">
          {runBudgetKeys.map((kind) => {
            const budget = run.budgets[kind];
            if (!budget) return null;
            return (
              <div key={kind} className={`budget ${budget.consumed >= budget.limit ? "limit-reached" : ""}`}>
                <dt>{budgetLabels[kind]}</dt>
                <dd>{budget.consumed} <span>из {budget.limit}</span></dd>
              </div>
            );
          })}
        </dl>
        <button
          type="button"
          className="run-details-toggle"
          aria-controls="run-details"
          aria-expanded={showDetails}
          onClick={() => setShowDetails(!showDetails)}
        >
          Детали <Icon name="chevron" size={14} />
        </button>
      </div>
      <div id="run-details" className="run-details" hidden={!showDetails}>
        <div className="run-metadata">
          <span className="branch-chip" title={run.branch}><Icon name="branch" size={14} /><code>{run.branch}</code></span>
          <code className="sha-chip" title={run.candidate_sha}>{run.candidate_sha.slice(0, 12)}</code>
          <span>{run.profile.execution?.mode === "docker" ? "Проверки в Docker" : "Проверки на хосте"}</span>
          {run.effective_route && <span>Маршрут · {run.effective_route}</span>}
          {run.allowed_actions.includes("set_review_mode") ? (
            <button className="run-control" onClick={() => onAction("set_review_mode")}>
              <Icon name="review" size={14} /> Режим ревью · {modeLabel}
            </button>
          ) : (
            <span>Ревью · {modeLabel}</span>
          )}
        </div>
        {showDetails && <AgentMetrics key={run.id} id={run.id} />}
        <pre className="document">{run.task_text}</pre>
      </div>
      {run.publication?.stale_reason && <p role="status" className="error">{run.publication.stale_reason}</p>}
      {run.stop && <RunStop run={run} onNode={onNode} />}
      {availableActions.length > 0 && (
        <div className="actions run-actions">
          {availableActions.map((action) => (
            <button
              key={action}
              className={["extend", "approve_plan", "check_changes", "publish", "resume"].includes(action) ? "primary" : ""}
              onClick={() => onAction(action)}
            >
              {actionName(run, action)}
            </button>
          ))}
        </div>
      )}
    </section>
  );
}

function ErrorMessage({ error }: { error: unknown }) {
  return error ? (
    <p role="alert" className="error">
      {error instanceof Error ? error.message : String(error)}
    </p>
  ) : null;
}

function App() {
  const cache = useQueryClient();
  const snapshot = useQuery({
    queryKey: ["snapshot"],
    queryFn: () => api<Snapshot>("/snapshot"),
  });
  const [selected, setSelected] = useState("");
  const [filter, setFilter] = useState("");
  const [status, setStatus] = useState("");
  const [tab, setTab] = useState<Tab>("Граф");
  const [selectedNode, setSelectedNode] = useState<string>();
  const [logJob, setLogJob] = useState<string>();
  const [mobileRunsOpen, setMobileRunsOpen] = useState(false);
  const [sequence, setSequence] = useState<number | undefined>();
  const [connected, setConnected] = useState(false);
  const [modal, setModal] = useState<string | null>(null);
  const cursor = useRef<number | undefined>(undefined);
  const runs = snapshot.data?.runs ?? [];
  const run = runs.find((value) => value.id === selected) ?? runs[0];
  useEffect(() => {
    if (!snapshot.data || cursor.current !== undefined) return;
    cursor.current = snapshot.data.sequence;
    const stream = new EventSource(`/api/v1/events?after=${cursor.current}`);
    let timer: ReturnType<typeof setTimeout> | undefined;
    stream.onopen = () => setConnected(true);
    stream.onerror = () => setConnected(false);
    stream.onmessage = (message) => {
      let event: Event;
      try {
        event = JSON.parse(message.data) as Event;
      } catch {
        return;
      }
      const previous = cursor.current ?? 0;
      cursor.current = acceptSequence(previous, event.sequence);
      if (event.sequence <= previous) return;
      if (!timer)
        timer = setTimeout(() => {
          void cache.invalidateQueries();
          timer = undefined;
        }, 100);
    };
    stream.addEventListener("resync_required", () => {
      void cache.invalidateQueries();
    });
    return () => {
      stream.close();
      if (timer) clearTimeout(timer);
      cursor.current = undefined;
    };
  }, [Boolean(snapshot.data), cache]);
  const filtered = runs.filter(
    (r) =>
      (!status || r.status === status) &&
      `${r.key} ${r.repo}`.toLowerCase().includes(filter.toLowerCase()),
  );
  function selectRun(id: string) {
    setSelected(id);
    setMobileRunsOpen(false);
    setLogJob(undefined);
    setSelectedNode(undefined);
    setSequence(undefined);
  }
  function inspectNode(id?: string) {
    setTab("Граф");
    setSequence(undefined);
    setSelectedNode(id);
    requestAnimationFrame(() => document.getElementById("run-panel")?.scrollIntoView({ block: "start" }));
  }
  return (
    <div className="app-shell">
      <header className="app-header">
        <div className="brand">
          <span className="logo" aria-hidden="true">
            <Icon name="loop" size={19} />
          </span>
          ReviewLoop
        </div>
        <span className="header-context">Локальный контроллер</span>
        <span
          className={`connection ${connected ? "online" : ""}`}
          role="status"
        >
          {connected ? "Подключён" : "Соединение восстанавливается"}
        </span>
        <button className="settings-button" onClick={() => setModal("settings")} aria-label="Настройки моделей">
          <Icon name="settings" /><span>Настройки</span>
        </button>
      </header>
      <div className="app-body">
        <aside className="sidebar" aria-label="Запуски">
          <button className="mobile-runs-toggle" aria-expanded={mobileRunsOpen} aria-controls="run-navigation" onClick={() => setMobileRunsOpen(!mobileRunsOpen)}>
            <Icon name="layers" /> Запуски <span>{runs.length}</span><Icon name="chevron" />
          </button>
          <div id="run-navigation" className={`sidebar-content ${mobileRunsOpen ? "open" : ""}`}>
          <button className="primary new-run-button" onClick={() => setModal("new")}>
            <Icon name="plus" /> Новый запуск
          </button>
          <label className="sr-only" htmlFor="run-filter">
            Поиск по ключу и репозиторию
          </label>
          <div className="run-search">
            <Icon name="search" />
            <input
              id="run-filter"
              type="search"
              placeholder="Ключ или репозиторий"
              value={filter}
              onChange={(e) => setFilter(e.target.value)}
            />
          </div>
          <label className="sr-only" htmlFor="status-filter">
            Статус запуска
          </label>
          <select
            id="status-filter"
            value={status}
            onChange={(e) => setStatus(e.target.value)}
          >
            <option value="">Все статусы</option>
            {[
              "running",
              "queued",
              "attention_required",
              "interrupted",
              "verified_local",
              "delivered",
              "cancelled",
              "failed",
            ].map((value) => (
              <option key={value} value={value}>
                {label(value)}
              </option>
            ))}
          </select>
          <div className="sidebar-list-heading">Запуски <span>{filtered.length}</span></div>
          <div className="run-list">
            {filtered.map((r) => (
              <button
                key={r.id}
                className={`run-item ${run?.id === r.id ? "selected" : ""}`}
                aria-current={run?.id === r.id ? "true" : undefined}
                onClick={() => selectRun(r.id)}
              >
                <span className="run-key">{r.key}{r.member && " · " + r.member.name}</span>
                <span className="run-description">
                  {r.repo.split("/").at(-1)}
                </span>
                <Badge status={r.status} />
              </button>
            ))}
            {filtered.length === 0 && !snapshot.isPending && <p className="muted small">Запуски не найдены</p>}
          </div>
          {(snapshot.data?.batches.length ?? 0) > 0 && (
            <section className="batches">
              <h3>Очереди</h3>
              {snapshot.data?.batches.map((batch) => (
                <BatchItem
                  key={batch.id}
                  batch={batch}
                  runs={runs}
                  onSelect={selectRun}
                />
              ))}
            </section>
          )}
          </div>
        </aside>
        <main className="main">
          <ErrorMessage error={snapshot.error} />
          {snapshot.isPending && <p role="status">Загрузка запусков…</p>}
          {!snapshot.isPending && !run && (
            <section className="empty">
              <h1>Первый запуск</h1>
              <p className="muted">
                Укажи репозиторий, задачу и профиль моделей.
              </p>
              <button className="primary" onClick={() => setModal("new")}>
                Создать запуск
              </button>
            </section>
          )}
          {run && (
            <>
              {run.member && !sequence && <WorkspacePanel batch={snapshot.data?.batches.find(b => b.id === run.batch_id)} runs={runs} selected={run.id} onSelect={selectRun} />}
              <RunOverview
                key={run.id}
                run={run}
                onAction={setModal}
                onNode={inspectNode}
              />
              <div className="tabs" role="tablist" aria-label="Данные запуска">
                {tabs.map((value, index) => (
                  <button
                    key={value}
                    role="tab"
                    id={`tab-${index}`}
                    aria-controls="run-panel"
                    aria-selected={tab === value}
                    tabIndex={tab === value ? 0 : -1}
                    onClick={() => setTab(value)}
                    onKeyDown={(event) => {
                      if (
                        event.key === "ArrowRight" ||
                        event.key === "ArrowLeft"
                      ) {
                        event.preventDefault();
                        const next =
                          (index +
                            (event.key === "ArrowLeft" ? -1 : 1) +
                            tabs.length) %
                          tabs.length;
                        setTab(tabs[next]);
                        document.getElementById(`tab-${next}`)?.focus();
                      }
                    }}
                  >
                    <Icon name={tabIcons[value]} size={16} />
                    {value}
                  </button>
                ))}
              </div>
              <section
                id="run-panel"
                className={tab === "Граф" ? undefined : "data-panel"}
                role="tabpanel"
                aria-labelledby={`tab-${tabs.indexOf(tab)}`}
              >
                {tab === "Граф" && (
                  <>
                    {sequence !== undefined && (
                      <div className="history-banner">
                        <span>Исторический срез №{sequence}</span>
                        <button onClick={() => {
                          setSequence(undefined);
                          setSelectedNode(undefined);
                        }}>К текущему состоянию</button>
                      </div>
                    )}
                    <Suspense fallback={<p role="status">Загрузка графа…</p>}>
                      <GraphView
                        run={run}
                        sequence={sequence}
                        selected={selectedNode}
                        onSelect={setSelectedNode}
                        renderInspector={(node, review) => <Inspector node={node} run={run} sequence={sequence} review={review}
                          onLogs={(jobId) => {
                            setLogJob(jobId);
                            setTab("Логи");
                          }}
                        />}
                      />
                    </Suspense>
                  </>
                )}
                {tab === "План" && (
                  <>
                    <h3>План</h3>
                    <code className="target">
                      {run.plan_version || "Версия ещё не сформирована"}
                    </code>
                    <pre className="document">
                      {run.plan || "План появится после работы планировщика."}
                    </pre>
                  </>
                )}
                {tab === "Ревью" && (
                  <Reviews
                    run={run}
                    onSelect={inspectNode}
                  />
                )}
                {tab === "Логи" && <Logs key={run.id} run={run} jobId={logJob} />}
                {tab === "Публикация" && <Publication run={run} />}
                {tab === "История" && (
                  <History
                    key={run.id}
                    run={run}
                    actionLabels={actionLabels}
                    onSequence={(value) => {
                      setSelectedNode(undefined);
                      setSequence(value);
                      setTab("Граф");
                    }}
                  />
                )}
              </section>
              <footer className="run-footer">
                {sequence
                  ? `Исторический срез #${sequence}`
                  : `Последнее изменение ${new Date(run.updated_at).toLocaleString("ru")}`}
                <span>Ревизия {run.revision}</span>
              </footer>
            </>
          )}
        </main>
      </div>
      {modal && (
        <Modal
          title={modal === "settings" ? "Настройки моделей" : modal === "new" ? "Новый запуск" : run ? actionName(run, modal) : actionLabels[modal]}
          onClose={() => setModal(null)}
        >
          {modal === "settings" ? <ModelSettings/> : modal === "new" ? (
            <NewRun
              onCreated={(id) => {
                selectRun(id);
                setModal(null);
              }}
            />
          ) : (
            run && (
              <ActionForm
                run={run}
                action={modal}
                onDone={() => setModal(null)}
              />
            )
          )}
        </Modal>
      )}
    </div>
  );
}

function Modal({
  title,
  children,
  onClose,
}: {
  title: string;
  children: React.ReactNode;
  onClose: () => void;
}) {
  const titleID = React.useId();
  const ref = useRef<HTMLDialogElement>(null);
  useEffect(() => {
    const dialog = ref.current;
    dialog?.showModal();
    return () => dialog?.close();
  }, []);
  return (
    <dialog ref={ref} onCancel={onClose} aria-labelledby={titleID}>
      <div className="dialog-heading">
        <h2 id={titleID}>{title}</h2>
        <button onClick={onClose} aria-label="Закрыть">
          ×
        </button>
      </div>
      {children}
    </dialog>
  );
}
function NewRun({onCreated}: {onCreated: (id: string) => void}) {
  const [mode, change] = useState("local");
  const [settings, showSettings] = useState(false);
  const [selected, select] = useState<string>();
  const models = useModels();
  const entries = models.data ?? [];
  const modelID = selected ?? entries.find(m => m.active)?.id ?? "";
  const missing = !!modelID && !entries.some(m => m.id === modelID);
  // A refresh in another tab must not switch the provider of a draft.
  useEffect(() => {
    if (models.isFetchedAfterMount && models.data && selected === undefined) select(modelID);
  }, [models.isFetchedAfterMount, models.data, modelID, selected]);
  return <>
    <div className="project-modes" role="group" aria-label="Тип проекта">
      {[["local", "Local", "GitHub или Git"], ["project", "Project", "Jira + GitLab"], ["workspace", "Workspace", "Несколько репозиториев"]].map(([id,title,detail]) =>
        <button key={id} type="button" aria-pressed={mode === id} onClick={() => change(id)}>
          <strong>{title}</strong><small>{detail}</small>
        </button>)}
    </div>
    <ModelPicker entries={entries} value={modelID} select={select} configure={() => showSettings(true)}/>
    <ErrorMessage error={models.error || (missing && "Подключение удалено. Выбери другую модель.")}/>
    <fieldset className="model-form" disabled={!models.isFetchedAfterMount || missing || !!models.error}>
      {mode === "workspace" ? <WorkspaceForm modelID={modelID} onCreated={onCreated}/> :
        <SingleRun key={mode} modelID={modelID} project={mode === "project"} onCreated={onCreated}/>}
    </fieldset>
    {settings && <Modal title="Настройки моделей" onClose={() => showSettings(false)}>
      <ModelSettings onChange={id => { select(id); showSettings(false); }}/>
    </Modal>}
  </>;
}
function SingleRun({ modelID, project, onCreated }: { modelID: string; project: boolean; onCreated: (id: string) => void }) {
  const cache = useQueryClient();
  const [profile, setProfile] = useState<Profile | undefined>();
  const [fromIssue, setIssue] = useState(false);
  const [fileError, setFileError] = useState("");
  const [inputError, setInputError] = useState("");
  const [reading, setReading] = useState(false);
  const fileInput = useRef<HTMLInputElement>(null);
  const needsProfile = !modelID || project || fromIssue;
  const operation = useRef(crypto.randomUUID());
  const mutation = useMutation({
    mutationFn: (input: unknown) => api<{ run_id: string }>("/runs", input),
    onSuccess: async (receipt) => {
      await cache.invalidateQueries();
      onCreated(receipt.run_id);
    },
  });
  return (
    <form
      onSubmit={(event) => {
        event.preventDefault();
        const fields = new FormData(event.currentTarget);
        if ((needsProfile && !profile) || (project && (!profile?.sources || profile.github)) || (fromIssue && !profile?.github)) {
          setInputError(!profile ? "Подключи модель или выбери JSON профиля." : project ? "Для Project нужен профиль с источником Jira." : "Для импорта Issue нужен профиль GitHub.");
          return;
        }
        mutation.mutate({
          operation_id: operation.current,
          key: fields.get("key"),
          repo: fields.get("repo"),
          base: fields.get("base"),
          task_text: fields.get("task") ?? "",
          github_issue: fromIssue ? Number(fields.get("issue")) : undefined,
          import_jira: project,
          task_source_label: "dashboard",
          bugfix: fields.get("bugfix") === "on",
          profile,
          saved_model_id: modelID || undefined,
          review_mode: fields.get("review_mode"),
          publish: fields.get("publish") === "on",
        });
      }}
    >
      <label>
        Ключ задачи
        <input name="key" placeholder="NOVA-142" required maxLength={80} />
      </label>
      <label>
        Репозиторий
        <input
          name="repo"
          placeholder="/absolute/path/to/repository"
          required
        />
      </label>
      <label>
        Базовая ветка
        <input name="base" defaultValue="HEAD" required />
      </label>
      {project ? <p className="muted">Описание и документы будут загружены по ключу Jira из источников профиля.</p> : <>
      <label className="checkbox"><input type="checkbox" checked={fromIssue} onChange={e=>{setIssue(e.target.checked);setInputError("");}}/> Импортировать GitHub Issue</label>
      {fromIssue ? <label>Номер Issue<input type="number" min={1} required name="issue" /></label> : <label>
        Задача
        <textarea
          name="task"
          rows={5}
          required
          placeholder="Требуемое поведение и критерии проверки"
        />
      </label>}</>}
      {!needsProfile && !profile && <p className="muted">Без профиля проекта завод запустит <code>go test ./...</code> на хосте. Для других проверок загрузи профиль.</p>}
      <details className="profile-options" open={project || fromIssue || !!profile || !!fileError}>
        <summary>Профиль проекта{needsProfile ? " · обязателен" : " · проверки и интеграции"}</summary>
        <label>Файл профиля JSON
          <input ref={fileInput} type="file" accept=".json,application/json" required={needsProfile} disabled={reading}
            onChange={async event => {
              const file = event.target.files?.[0];
              setInputError("");
              setReading(true);
              setProfile(undefined);
              try {
                if (file) {
                  const data = JSON.parse(await file.text());
                  if (!data || data.schema_version !== 1) throw Error();
                  setProfile(data);
                }
                setFileError("");
              } catch {
                setFileError("Проверь JSON профиля и schema_version.");
              } finally { setReading(false); }
            }}/>
        </label>
        {(profile || fileError) && <button type="button" onClick={() => {
          if (fileInput.current) fileInput.current.value = "";
          setProfile(undefined);
          setFileError("");
        }}>Убрать профиль</button>}
        {modelID && <p className="muted">Выбранная модель заменит модели всех ролей и отключит резервные подключения профиля.</p>}
      </details>
      <ReviewModeField />
      <label className="checkbox">
        <input name="bugfix" type="checkbox" /> Исправление ошибки · начать с регрессионного теста (нужен regression_image)
      </label>
      <label className="checkbox">
        <input name="publish" type="checkbox" disabled={!profile?.github && !profile?.gitlab}/> {!profile?.github && !profile?.gitlab ? "Опубликовать после проверки · добавь GitHub или GitLab в профиль" : profile?.github ? "Разрешить публикацию PR через GitHub" : "Разрешить публикацию MR через GitLab"}
      </label>
      <ErrorMessage error={fileError || inputError || mutation.error} />
      <button type="submit" className="primary" disabled={mutation.isPending || reading || !!fileError || (needsProfile && !profile)}>
        {mutation.isPending ? "Создание…" : "Запустить"}
      </button>
    </form>
  );
}
function ActionForm({
  run,
  action,
  onDone,
}: {
  run: Run;
  action: string;
  onDone: () => void;
}) {
  const cache = useQueryClient();
  const operation = useRef(crypto.randomUUID());
  const revision = useRef(run.revision);
  const [increments, setIncrements] = useState<Record<string, string>>({});
  const blockingBudget = action === "extend" ? run.stop?.budget : undefined;
  const blockingJobId =
    blockingBudget === "provider_attempts" ? run.stop?.job_id : undefined;
  const jobs = useQuery({
    queryKey: ["jobs", run.id],
    queryFn: () => api<Job[]>(`/runs/${run.id}/jobs`),
    enabled: Boolean(blockingJobId),
  });
  const blockingJob = jobs.data?.find((job) => job.id === blockingJobId);
  const budgets: {
    budget: string;
    limit: number;
    consumed: number;
    title: string;
    job_id?: string;
  }[] = [];
  if (action === "extend") {
    for (const key of runBudgetKeys) {
      const budget = run.budgets[key];
      if (budget && (budget.consumed >= budget.limit || key === blockingBudget))
        budgets.push({ ...budget, budget: key, title: budgetLabels[key] });
    }
  }
  if (blockingJob) {
    for (const job of jobs.data ?? []) {
      const sameRound =
        job.kind === blockingJob.kind &&
        job.round === blockingJob.round &&
        job.target === blockingJob.target;
      const exhausted =
        job.status !== "succeeded" && job.attempts >= job.attempt_limit;
      if (job.id !== blockingJob.id && !(sameRound && exhausted)) continue;
      budgets.push({
        budget: "provider_attempts",
        title: `Попытки модели · ${label(job.role)}`,
        limit: job.attempt_limit,
        consumed: job.attempts,
        job_id: job.id,
      });
    }
  }
  const budgetRows = budgets.map((budget) => {
    const key = budget.job_id ?? budget.budget;
    const value = increments[key] ?? "2";
    const add = Number(value);
    const blocking = budget.budget === blockingBudget && budget.job_id === blockingJobId;
    const valid =
      value !== "" && Number.isInteger(add) && add >= (blocking ? 1 : 0) && add <= 1000;
    return { ...budget, key, value, add, blocking, valid };
  });
  const canExtend =
    budgetRows.some((row) => row.blocking) && budgetRows.every((row) => row.valid);
  const mutation = useMutation({
    mutationFn: (params: unknown) =>
      api(`/runs/${run.id}/actions`, {
        operation_id: operation.current,
        expected_revision: revision.current,
        action,
        params,
      }),
    onSuccess: async () => {
      await cache.invalidateQueries();
      onDone();
    },
    onError: (error) => {
      if (error instanceof APIError && error.code === "revision_conflict")
        void cache.invalidateQueries();
    },
  });
  return (
    <form
      onSubmit={(event) => {
        event.preventDefault();
        if (action === "extend" && !canExtend) return;
        const fields = new FormData(event.currentTarget);
        const params: Record<string, unknown> = Object.fromEntries(fields);
        if (action === "extend") {
          params.extensions = budgetRows
            .filter(({ add }) => add > 0)
            .map(({ budget, add, job_id }) => ({ budget, add, job_id }));
        }
        if (action === "approve_plan") params.plan_version = run.plan_version;
        mutation.mutate(params);
      }}
    >
      {(action === "revalidate" || action === "re_review") && (
        <p>Запуск продолжится с расходом бюджета. Если включена публикация, контроллер сможет обновить {run.profile.github ? "PR" : "MR"}.</p>
      )}
      {action === "set_review_mode" && (
        <>
          <ReviewModeField initial={run.review_mode ?? "standard"} />
          <p className="muted">Режим применяется к следующему решению арбитра. В строгом режиме блокируют и мелкие подтверждённые замечания в рамках задачи.</p>
        </>
      )}
      {action === "approve_plan" && (
        <>
          <code>{run.plan_version}</code>
          <pre className="document approval">{run.plan}</pre>
        </>
      )}
      {action === "publish" && (
        <p>
          {run.repo}
          <br />
          {run.branch}
          <br />
          <code>{run.candidate_sha}</code>
        </p>
      )}
      {action === "feedback" && (
        <p>Завод прочитает обсуждения {run.profile.github ? "PR" : "MR"}. Режим профиля определяет, какие замечания попадут на ручное рассмотрение, а какие запустят исправление и обновление ветки.</p>
      )}
      {action === "accept" && (
        <>
          <input type="hidden" name="candidate_sha" value={run.candidate_sha} />
          <code>{run.candidate_sha}</code>
          <label>Критерий
            <select name="criterion" required>
              {run.profile.criteria?.filter(c => c.manual && run.gates["accept:" + c.id]?.sha !== run.candidate_sha)
                .map(c => <option key={c.id} value={c.id}>{c.id} · {c.expected}</option>)}
            </select>
          </label>
          <label>Результат проверки<textarea name="reason" required rows={3} /></label>
        </>
      )}
      {action === "answer" && (
        <label>
          Уточнение
          <textarea name="text" required rows={5} />
        </label>
      )}
      {action === "extend" && (
        <>
          <div className="budget-extension-list">
            {budgetRows.map((row) => (
              <fieldset
                className="budget-extension"
                key={row.key}
                disabled={mutation.isPending}
              >
                <legend>{row.title}</legend>
                <div className="budget-extension-meta">
                  <span>Использовано {row.consumed}</span>
                  {row.blocking && <span className="budget-blocker">Остановил запуск</span>}
                </div>
                <div className="budget-extension-grid">
                  <div>
                    <span>Текущий лимит</span>
                    <strong>{row.limit}</strong>
                  </div>
                  <label>
                    Добавить
                    <input
                      type="number"
                      min={row.blocking ? 1 : 0}
                      max={1000}
                      aria-label={`Добавить · ${row.title}`}
                      value={row.value}
                      onChange={(event) =>
                        setIncrements({ ...increments, [row.key]: event.target.value })
                      }
                      required
                    />
                  </label>
                  <div className="budget-extension-result">
                    <span>Новый лимит</span>
                    <output aria-label={`Новый лимит · ${row.title}`}>
                      {row.valid ? row.limit + row.add : "—"}
                    </output>
                  </div>
                </div>
              </fieldset>
            ))}
          </div>
          {blockingJobId && jobs.isPending && (
            <p role="status">Загрузка лимита попыток модели…</p>
          )}
          {blockingJobId && !blockingJob && !jobs.isPending && (
            <ErrorMessage error={jobs.error ?? "Лимит попыток не найден. Обновите запуск."} />
          )}
          {budgetRows.some((row) => !row.blocking) && (
            <p className="muted budget-extension-hint">Для остальных бюджетов 0 оставляет лимит прежним.</p>
          )}
        </>
      )}
      {action === "check_changes" && (
        <p>ReviewLoop возьмёт сохранённые изменения автора и запустит обязательные проверки из профиля. Текущий план сохранится.</p>
      )}
      {["cancel", "resume", "check_changes"].includes(action) && (
        <label>
          Причина
          <textarea name="reason" required rows={2} />
        </label>
      )}
      <ErrorMessage error={mutation.error} />
      <button
        type="submit"
        className="primary"
        disabled={
          mutation.isPending ||
          (action === "extend" && !canExtend) ||
          (mutation.error instanceof APIError &&
            mutation.error.code === "revision_conflict")
        }
      >
        {mutation.isPending ? "Применение…" : action === "set_review_mode" ? "Сохранить режим" : action === "extend" ? "Применить и продолжить" : actionName(run, action)}
      </button>
    </form>
  );
}
function Inspector({
  node,
  run: liveRun,
  sequence,
  review,
  onLogs,
}: {
  node: GraphNode;
  run: Run;
  sequence?: number;
  review?: ReviewRound;
  onLogs: (jobId: string) => void;
}) {
  const historical = useQuery({
    queryKey: ["run-history", liveRun.id, sequence],
    queryFn: () => api<Run>(`/runs/${liveRun.id}?at_sequence=${sequence}`),
    enabled: sequence !== undefined,
  });
  const run = historical.data ?? liveRun;
  const jobs = useQuery({
    queryKey: ["jobs", run.id, sequence],
    queryFn: () =>
      api<Job[]>(
        `/runs/${run.id}/jobs${sequence === undefined ? "" : `?at_sequence=${sequence}`}`,
      ),
    enabled: node.kind === "job",
  });
  const selected = jobs.data?.find((job) => job.id === node.job_id);
  const isReviewStage = node.kind === "stage" && (node.stage === "code_review" || node.stage === "plan_review");
  const work = node.kind === "job" ? describeWork(node, run, sequence !== undefined) : undefined;
  const finding = run.findings.find((value) => value.id === node.finding_id);
  const decision = finding && run.decisions.find((value) => value.finding_id === finding.id);
  const gateNames: Record<string, string> = {
    plan_review: "plan",
    code_review: "code",
    verify_delivery: "publication",
  };
  const gateKey = node.kind === "gate" ? node.id.slice(5) : (gateNames[node.stage] ?? node.stage);
  const gate = ["stage", "gate"].includes(node.kind) ? run.gates[gateKey] : undefined;
  const kindLabel: Record<string, string> = {
    stage: "Сведения об этапе",
    finding: "Замечание ревью",
    gate: "Доказательство",
    job: label(node.label),
  };

  return (
    <aside className="inspector" aria-label="Детали узла">
      <div className="inspector-type">{kindLabel[node.kind] ?? "Детали"}</div>
      {sequence !== undefined && historical.isPending ? (
        <p role="status">Загрузка исторического среза…</p>
      ) : historical.error ? (
        <ErrorMessage error={historical.error} />
      ) : (
        <>
          <h2>{finding?.title ?? work?.title ?? (node.kind === "gate" ? "Результат этапа" : label(node.label))}</h2>
          <Badge status={node.job_outcome ?? node.status} />
          {isReviewStage && <ReviewProgress round={review} running={sequence === undefined && node.status === "running"} />}
          {node.job_review && <ReviewJobReport node={node} />}
          {node.job_blockers?.length ? (
            <section className="job-result">
              <h3>Что мешало подготовить план</h3>
              <ul>{node.job_blockers.map((blocker, index) => <li key={index}>{blocker}</li>)}</ul>
            </section>
          ) : node.job_summary && <p className="job-summary">{node.job_summary}</p>}
          {node.job_plan && (
            <details>
              <summary>{node.job_blockers?.length ? "Черновик из ответа" : "План этой работы"}</summary>
              <pre className="document">{node.job_plan}</pre>
            </details>
          )}
          {selected && (
            <div className="inspector-details">
              <JobActivity key={selected.attempt_id ?? selected.id} run={run} job={selected} historical={sequence !== undefined} showRound={node.job_outcome !== "clarification_required"} />
              <details className="job-target">
                <summary>Версия входов</summary>
                <code className="target">{selected.target}</code>
              </details>
              {sequence === undefined && (selected.status === "running" || selected.finished_at) && (
                <button className="job-log-link" onClick={() => onLogs(selected.id)}><Icon name="logs" /> Открыть лог <Icon name="arrow" /></button>
              )}
              <ErrorMessage error={selected.error} />
              {selected.artifact_id && (
                <details>
                  <summary>Ответ модели</summary>
                  <ArtifactView key={selected.artifact_id} id={selected.artifact_id} />
                </details>
              )}
            </div>
          )}
          {node.kind === "job" && <ErrorMessage error={jobs.error} />}
          {finding && (
            <div className="inspector-details finding">
              {finding.location && <code>{finding.location}</code>}
              {[["Сценарий", finding.scenario], ["Последствия", finding.impact], ["Доказательства", finding.evidence], ["Предлагаемое исправление", finding.suggested_fix]].map(
                ([title, value]) => value && <div key={title}><h3>{title}</h3><p>{value}</p></div>,
              )}
              {decision && (
                <div>
                  <h3>Решение арбитра</h3>
                  <p><strong>{label(decision.verdict)}</strong></p>
                  <p>{decision.evidence}</p>
                  {decision.counterargument && <p>Контраргумент · {decision.counterargument}</p>}
                  {decision.origin && <p>{label(decision.origin)} · {label(decision.severity ?? "")}</p>}
                  {decision.refs?.map((ref, i) => <div key={i}><code>{ref.path}:{ref.line} {ref.symbol}</code></div>)}
                  {decision.test_artifact_id && <details>
                    <summary>Проверка регрессии</summary>
                    <ArtifactView id={decision.test_artifact_id} />
                  </details>}
                </div>
              )}
            </div>
          )}
          {gate && (
            <div className="inspector-details">
              <h3>Доказательства</h3>
              <code className="target">{gate.target}</code>
              <p className="muted small">{new Date(gate.observed_at).toLocaleString("ru")}</p>
              {(gate.artifact_ids ?? []).map((id) => (
                <details key={id}>
                  <summary>Артефакт {id.slice(0, 8)}</summary>
                  <ArtifactView id={id} />
                </details>
              ))}
            </div>
          )}
          {node.kind === "stage" && node.stage === run.phase && <CurrentStageDetails run={run} />}
          {node.kind === "stage" && !isReviewStage && !gate && !(node.stage === run.phase && run.stop) && (
            <p className="muted">Выбери работу или замечание, чтобы посмотреть подробности.</p>
          )}
        </>
      )}
    </aside>
  );
}

function Reviews({
  run,
  onSelect,
}: {
  run: Run;
  onSelect: (id: string) => void;
}) {
  const jobs = useQuery({
    queryKey: ["jobs", run.id],
    queryFn: () => api<Job[]>(`/runs/${run.id}/jobs`),
  });
  return (
    <>
      <h3>Независимые ревью</h3>
      <div className="table-wrap">
        <table>
          <thead>
            <tr>
              <th>Роль</th>
              <th>Этап</th>
              <th>Попытки</th>
              <th>Результат</th>
            </tr>
          </thead>
          <tbody>
            {jobs.data
              ?.filter(
                (job) =>
                  job.role.startsWith("review_") || job.role === "adjudicator" || job.role === "test_generator",
              )
              .map((job) => (
                <tr key={job.id}>
                  <td>{label(job.role)}</td>
                  <td>{label(job.kind)}</td>
                  <td>{job.attempts}</td>
                  <td>
                    <Badge status={job.status} />
                  </td>
                </tr>
              ))}
          </tbody>
        </table>
      </div>
      <ErrorMessage error={jobs.error} />
      <h3 className="section-title">Замечания</h3>
      {run.findings.map((finding) => (
        <button
          className="finding-button"
          key={finding.id}
          onClick={() => onSelect(finding.id)}
        >
          <Badge status={run.decisions.find((item) => item.finding_id === finding.id)?.severity ?? finding.severity} />
          <span>{finding.title}<code>{finding.location}</code></span>
        </button>
      ))}
      {run.findings.length === 0 && (
        <p className="muted">Сохранённых замечаний пока нет.</p>
      )}
    </>
  );
}
function Logs({ run, jobId }: { run: Run; jobId?: string }) {
  const files = useQuery({
    queryKey: ["artifacts", run.id],
    queryFn: () => api<Artifact[]>(`/runs/${run.id}/artifacts`),
  });
  const jobs = useQuery({
    queryKey: ["jobs", run.id],
    queryFn: () => api<Job[]>(`/runs/${run.id}/jobs`),
  });
  const [selected, setSelected] = useState("");
  const choices = [
    ...(files.data?.filter(
      (a) => ["provider_log", "skill_selection", "mr_description"].includes(a.kind) || a.kind.startsWith("check:"),
    ) ?? []),
    ...(jobs.data
      ?.filter((job) => job.status === "running")
      .map((job) => ({
        id: `live:${job.id}`,
        job_id: job.id,
        kind: `${label(job.role)} · в работе`,
      })) ?? []),
  ];
  function logLabel(a: (typeof choices)[number]) {
    if (a.kind === "mr_description") return run.profile.github ? "Черновик описания PR" : "Черновик описания MR";
    const role = jobs.data?.find((job) => job.id === a.job_id)?.role;
    if (a.kind === "skill_selection") return "Скиллы · " + label(role ?? "агент");
    return a.kind === "provider_log" ? label(role ?? a.kind) : a.kind;
  }
  const current = choices.find((a) => a.id === selected) ??
    (jobId ? choices.filter((a) => a.job_id === jobId).at(-1) : choices.at(-1));
  const live = current?.id.startsWith("live:");
  const query = useQuery({
    queryKey: ["log", current?.id],
    queryFn: () =>
      api<ArtifactPage>(
        live
          ? `/runs/${run.id}/jobs/${current!.id.slice(5)}/log`
          : `/artifacts/${current!.id}`,
      ),
    enabled: Boolean(current),
    refetchInterval: live ? 1000 : false,
  });
  const [search, setSearch] = useState("");
  const scrollRef = useRef<HTMLDivElement>(null);
  const lines = (query.data?.content ?? "")
    .split("\n")
    .slice(-10000)
    .filter(
      (line) => !search || line.toLowerCase().includes(search.toLowerCase()),
    );
  const virtual = useVirtualizer({
    count: lines.length,
    getScrollElement: () => scrollRef.current,
    estimateSize: () => 24,
    overscan: 8,
  });
  return (
    <>
      <div className="log-toolbar">
        <label>
          Работа
          <select
            value={current?.id ?? ""}
            onChange={(e) => setSelected(e.target.value)}
          >
            {!current && <option value="" disabled>{files.isPending || jobs.isPending ? "Загрузка…" : "Лог пока недоступен"}</option>}
            {choices.map((a) => (
              <option key={a.id} value={a.id}>
                {logLabel(a)} · {a.id.replace(/^live:/, "").slice(0, 8)}
              </option>
            ))}
          </select>
        </label>
        <label>
          Поиск в загруженной части
          <input value={search} onChange={(e) => setSearch(e.target.value)} />
        </label>
      </div>
      <ErrorMessage error={files.error || query.error} />
      {!current && !files.isPending && !jobs.isPending && choices.length === 0 && (
        <p className="muted">Вывод появится после запуска первой работы.</p>
      )}
      <div className="log" ref={scrollRef} aria-label="Вывод работы">
        <div style={{ height: virtual.getTotalSize(), position: "relative" }}>
          {virtual.getVirtualItems().map((item) => (
            <div
              className="log-line"
              key={item.key}
              style={{
                position: "absolute",
                top: 0,
                left: 0,
                width: "100%",
                height: item.size,
                transform: `translateY(${item.start}px)`,
              }}
            >
              <span>{item.index + 1}</span>
              {lines[item.index]}
            </div>
          ))}
        </div>
      </div>
      {query.data?.next_cursor && (
        <button
          onClick={async () => {
            const next = await api<ArtifactPage>(
              `/artifacts/${current!.id}?cursor=${query.data!.next_cursor}`,
            );
            queryClient.setQueryData(["log", current!.id], next);
          }}
        >
          Следующая часть вывода
        </button>
      )}
      <p className="muted small">
        До 64 KiB на страницу · поиск по текущей странице
      </p>
    </>
  );
}
function Publication({ run }: { run: Run }) {
  const p = run.publication;
  return (
    <>
      <h3>Готовность к доставке</h3>
      {run.review_notes?.some(n => n.pending) && (
        <details open={run.stop?.category === "clarification_required"}>
          <summary>Замечания {run.profile.github ? "PR" : "MR"} в работе</summary>
          {run.review_notes.filter(n => n.pending).map(n =>
            <p key={n.note_id}><code>#{n.note_id} · {n.head_sha.slice(0, 8)}</code> {n.text}</p>)}
        </details>
      )}
      {run.review_notes?.some(n => n.suggestion) && (
        <details>
          <summary>Замечания {run.profile.github ? "PR" : "MR"} для ручного рассмотрения</summary>
          {run.review_notes.filter(n => n.suggestion).map((n, index) =>
            <p key={index}><code>#{n.note_id} · {n.head_sha.slice(0, 8)} · {n.category}</code> {n.text}</p>)}
        </details>
      )}
      <table>
        <tbody>
          {["plan", "checks", "code"].map((kind) => (
            <tr key={kind}>
              <td>
                {kind === "plan"
                  ? "Ревью плана"
                  : kind === "code"
                    ? "Ревью кода"
                    : "Локальные проверки"}
              </td>
              <td>{run.gates[kind] ? "✓ Сохранены" : "Ожидаются"}</td>
            </tr>
          ))}
          <tr>
            <td>{run.profile.github ? "Pull Request" : "Merge Request"}</td>
            <td>
              {p?.mr_url ? (
                <a href={p.mr_url} target="_blank" rel="noreferrer">
                  {run.profile.github ? "PR #" : "MR !"}{p.mr_iid} ↗
                </a>
              ) : (
                "Ожидает публикации"
              )}
            </td>
          </tr>
          <tr>
            <td>{run.profile.github ? "Actions" : "Pipeline"}</td>
            <td>
              {p?.ci_outcome === "disabled" ? "Отключено профилем" : p?.pipeline_id ? `#${p.pipeline_id} · ${p.status}` : "Ожидается"}
            </td>
          </tr>
          {run.profile.criteria?.map(c => (
            <tr key={c.id}>
              <td>{c.id} · {c.expected}</td>
              <td>{run.gates["accept:" + c.id]?.sha === run.candidate_sha ? "Подтверждено" : c.manual ? "Нужна ручная проверка" : "Ожидается"}</td>
            </tr>
          ))}
          {run.next_poll_at_ms && run.status === "queued" && <tr><td>Следующая проверка CI</td><td>{new Date(run.next_poll_at_ms).toLocaleTimeString("ru")}</td></tr>}
          {p?.ci_outcome && <tr><td>Обязательные проверки CI</td><td>{p.ci_outcome === "passed" ? "Пройдены" : p.ci_outcome === "disabled" ? "Отключены" : p.ci_outcome}</td></tr>}
          {p?.merge_status && <tr><td>{run.profile.github ? "GitHub" : "GitLab"}</td><td>{p.merge_status === "not_approved" ? "Ждёт одобрения" : p.ready && p.merge_status === "mergeable" ? "Можно сливать" : p.merge_status}</td></tr>}
          {Object.entries(p?.jobs ?? {}).map(([name, status]) => (
            <tr key={name}>
              <td>
                <code>{name}</code>
              </td>
              <td>{status}{p?.job_evidence?.[name] && <code> · {p.job_evidence[name].project_id}/{p.job_evidence[name].pipeline_id}/{p.job_evidence[name].job_id}</code>}</td>
            </tr>
          ))}
          <tr>
            <td>Проверенный candidate</td>
            <td>
              <code>{run.candidate_sha}</code>
            </td>
          </tr>
          <tr>
            <td>Последний readback</td>
            <td>
              {p?.observed_at
                ? new Date(p.observed_at).toLocaleString("ru")
                : "Ожидается"}
            </td>
          </tr>
        </tbody>
      </table>
    </>
  );
}
function WorkspaceForm({modelID, onCreated}: {modelID: string; onCreated: (id: string) => void}) {
  const [manifest, setManifest] = useState<{key?: string; task_text?: string; sources?: unknown; components?: {name: string}[]}>();
  const [problem, setProblem] = useState("");
  const cache = useQueryClient();
  const operation = useRef(crypto.randomUUID());
  const create = useMutation({
    mutationFn: async (data: unknown) => {
      const receipt = await api<{batch_id: string}>("/workspaces", data);
      return api<Batch>("/batches/" + receipt.batch_id);
    },
    onSuccess: async b => { await cache.invalidateQueries(); onCreated(b.run_ids[0]); },
  });
  return <form onSubmit={event => {
    event.preventDefault();
    if (!manifest) return;
    const data = new FormData(event.currentTarget);
    create.mutate({...manifest, saved_model_id:modelID || undefined, key:data.get("key"), operation_id:operation.current,
      task_text:manifest.sources ? undefined : data.get("task"), publish:data.has("publish")});
  }}>
    {modelID && <p className="muted">Выбранная модель заменит модели и резервные подключения всех компонентов. Проверки останутся из профилей.</p>}
    <label>Манифест Workspace
      <input required type="file" accept=".json,application/json" onChange={async e=>{
        setManifest(undefined);
        const file=e.target.files?.[0];
        if(!file) return;
        try {
          const input=JSON.parse(await file.text());
          if (!Array.isArray(input?.components) || !input.components.length ||
            !input.components.every((c:{name?:string})=>typeof c?.name==="string")) throw Error();
          setManifest(input); setProblem("");
        } catch {setProblem("Проверь JSON и список components.");}
      }}/>
    </label>
    <p className="muted">Укажи в JSON абсолютные пути на компьютере контроллера. Общие команды ревью, проверки API и интеграции выполняются на хосте. Используй только доверенный манифест.</p>
    {manifest && <>
      <p>{manifest.components?.map(c=>c.name).join(" · ")}</p>
      <label>Ключ задачи<input required name="key" defaultValue={manifest.key}/></label>
      {manifest.sources ? <p>Общие требования будут загружены из Jira.</p> :
        <label>Общая задача<textarea required rows={4} name="task" defaultValue={manifest.task_text}/></label>}
      <label className="checkbox"><input type="checkbox" name="publish"/> Разрешить публикацию всех MR с обязательным GitLab CI</label>
    </>}
    <ErrorMessage error={problem || create.error}/>
    <button type="submit" className="primary" disabled={!manifest || create.isPending}>Запустить Workspace</button>
  </form>;
}

function WorkspacePanel({batch,runs,selected,onSelect}: {batch?:Batch; runs:Run[];selected:string;onSelect:(id:string)=>void}) {
  const [artifact, setArtifact] = useState("");
  const w=batch?.workspace;
  if(!batch || !w) return null;
  const nodes=batch.run_ids.map(id=>runs.find(r=>r.id===id)).filter((r):r is Run=>!!r);
  const levels = new Map<string, number>();
  nodes.forEach(r => levels.set(r.member!.name, Math.max(0,...(r.member!.depends_on??[]).map(d=>(levels.get(d)??0)+1))));
  const waiting=nodes.some(r=>["cancelled","failed","attention_required","interrupted"].includes(r.status));
  return <section className="workspace-panel" aria-label="Граф Workspace">
    <strong>Workspace · {w.key}</strong> · {w.status === "cancelled" ? "Остановлен" : waiting ? "Нужно действие" : label(w.status)} {batch.paused && " · Пауза"}
    <div className="workspace-flow">
      {[...new Set(levels.values())].sort((a,b)=>a-b).map(level=>
        <div key={level} className="workspace-level">
          {nodes.filter(r=>levels.get(r.member!.name)===level).map(r=>
            <div className="workspace-node" key={r.id}>
              <button aria-pressed={r.id===selected} onClick={()=>onSelect(r.id)}>
                <strong>{r.member!.name}</strong>
                {r.member?.depends_on?.length ? <small>После {r.member.depends_on.join(", ")}</small> : null}
                <span>{r.member?.merged ? "MR слит" : label(r.status)}</span><code>{r.candidate_sha.slice(0,8)}</code>
              </button>
              {r.publication?.mr_url && <a href={r.publication.mr_url} target="_blank" rel="noreferrer">MR !{r.publication.mr_iid} · CI {r.publication.status}</a>}
            </div>)}
        </div>)}
    </div>
    {w.status === "cancelled" ? <p>Чтобы продолжить Workspace, выберите остановленный компонент и укажите причину.</p> : w.message && <p role="alert">{w.message} · После исправления продолжи очередь.</p>}
    <details><summary>Общий план и проверки</summary>
      <pre>{w.plan}</pre>
      {w.artifacts?.map((a,i)=><button key={a} aria-pressed={artifact===a} onClick={()=>setArtifact(artifact===a ? "" : a)}>{["Ревью","Контракты","Интеграция"][i]}</button>)}
      {artifact && w.artifacts?.includes(artifact) && <ArtifactView key={artifact} id={artifact}/>}
      {w.verified_set && <p>Проверенный набор · <code>{w.verified_set.slice(0,12)}</code></p>}
    </details>
  </section>;
}

function BatchItem({
  batch,
  runs,
  onSelect,
}: {
  batch: Batch;
  runs: Run[];
  onSelect: (id: string) => void;
}) {
  const cache = useQueryClient();
  const mutation = useMutation({
    mutationFn: () =>
      api(`/batches/${batch.id}/actions`, {
        operation_id: crypto.randomUUID(),
        expected_revision: batch.revision,
        action: batch.paused ? "resume" : "pause",
        params: {},
      }),
    onSuccess: () => cache.invalidateQueries(),
  });
  return (
    <details>
      <summary>
        {batch.title || batch.id.slice(0, 8)} ·{" "}
        {batch.paused ? "Пауза" : batch.workspace ? label(batch.workspace.status) : "Активна"}
      </summary>
      {batch.workspace?.status !== "cancelled" && (
        <button disabled={mutation.isPending} onClick={() => mutation.mutate()}>
          {batch.paused ? "Продолжить очередь" : "Пауза очереди"}
        </button>
      )}
      <ErrorMessage error={mutation.error} />
      {batch.run_ids.map((id) => (
        <button className="batch-run" key={id} onClick={() => onSelect(id)}>
          {runs.find(run => run.id === id)?.member?.name ?? runs.find(run => run.id === id)?.key ?? id}
        </button>
      ))}
    </details>
  );
}

createRoot(document.getElementById("root")!).render(
  <React.StrictMode>
    <QueryClientProvider client={queryClient}>
      <App />
    </QueryClientProvider>
  </React.StrictMode>,
);
