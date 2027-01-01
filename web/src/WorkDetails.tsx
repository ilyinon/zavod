import { useEffect, useMemo, useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { api, label, type ArtifactPage, type GraphNode, type Job, type Run } from "./api";
import { Icon } from "./Icon";
import { summarizeJobLog, type WorkEvent } from "./jobActivity";
import { readReviewFeedback } from "./reviewFeedback";

const rolePurpose: Record<string, string> = {
  planner: "Готовит план по задаче и исходникам.",
  author: "Вносит изменения в рабочую копию по принятому плану.",
  adjudicator: "Сверяет замечания с исходниками и решает, какие требуют исправления.",
  diagnostician: "Разбирает сбой и определяет, что нужно исправить для продолжения.",
  review_correctness: "Сверяет поведение с требованиями и проверяет обработку ошибок.",
  review_compatibility: "Проверяет, сохраняются ли контракты API, форматы данных и поведение для существующих клиентов.",
  review_minimalism: "Ищет дублирование, лишние изменения и ненужные абстракции.",
  review_consistency: "Сверяет решения с планом, тестами и правилами проекта.",
};

export const reviewRoles = ["review_correctness", "review_compatibility", "review_minimalism", "review_consistency"];

export type ReviewRound = { number: number; jobs: GraphNode[] };

function verdictText(verdicts: Record<string, number>) {
  return Object.entries(verdicts).map(([verdict, count]) => `${label(verdict)} · ${count}`).join("   ");
}

const plannerTitles: Record<string, string> = {
  clarification_required: "План требует уточнения",
  plan_prepared: "План подготовлен",
  plan_review_passed: "План для реализации",
};

export function describeWork(node: GraphNode, run: Run, historical: boolean) {
  const plan = node.stage === "plan_review";
  const target = plan ? "плана" : "кода";
  const titles: Record<string, string> = {
    planner: "Подготовка плана",
    test_generator: "Генерация регрессионного теста",
    author: node.round && node.round > 1 ? "Доработка кода" : "Реализация плана",
    adjudicator: `Разбор замечаний по ${plan ? "плану" : "коду"}`,
    diagnostician: "Диагностика сбоя",
    review_correctness: `Проверка корректности ${target}`,
    review_compatibility: `Проверка совместимости ${target}`,
    review_minimalism: `Поиск лишней сложности в ${plan ? "плане" : "коде"}`,
    review_consistency: `Сверка ${target} с правилами проекта`,
  };
  const title = node.job_title || plannerTitles[node.job_outcome ?? ""] || titles[node.label] || label(node.stage);
  if (node.job_review) {
    const { findings, verdicts } = node.job_review;
    const summary = findings?.length
      ? findings[0].title + (findings.length > 1 ? ` и ещё ${findings.length - 1}` : "")
      : verdicts ? verdictText(verdicts) : "Замечаний нет";
    return { title, summary };
  }
  if (reviewRoles.includes(node.label) || node.label === "adjudicator") {
    return { title, summary: rolePurpose[node.label] };
  }
  if (node.job_title || node.job_summary || node.job_outcome) return { title, summary: node.job_summary };
  if (!historical && node.label === "author" && run.status === "running" &&
      run.phase === node.stage && ["pending", "running"].includes(node.status)) {
    const findings = readReviewFeedback(run.feedback)?.findings ?? [];
    if (findings.length > 0) {
      return {
        title: "Исправление замечаний ревью",
        summary: findings[0].title + (findings.length > 1 ? ` и ещё ${findings.length - 1}` : ""),
      };
    }
  }
  return { title, summary: undefined };
}

export function ReviewProgress({ round, running }: { round?: ReviewRound; running: boolean }) {
  const jobs = round?.jobs ?? [];
  const reports = reviewRoles.filter((role) => jobs.some((job) => job.label === role && job.status === "succeeded")).length;
  const active = jobs.filter((job) => reviewRoles.includes(job.label) && job.status === "running");
  const arbiter = jobs.find((job) => job.label === "adjudicator");
  return (
    <section className="stage-current-detail" aria-label="Ход ревью">
      {round && <h3>Раунд {round.number}</h3>}
      <p>Четыре ревьюера независимо проверяют работу. Если есть замечания, арбитр решает, какие передать на исправление.</p>
      {round && <p><strong>Получено {reports} из {reviewRoles.length} отчётов</strong></p>}
      {running && active.length > 0 && <p>Сейчас в работе · {active.map((job) => label(job.label)).join(", ")}</p>}
      {arbiter && <p>Арбитр · {label(arbiter.status)}{arbiter.job_review?.verdicts && ` · ${verdictText(arbiter.job_review.verdicts)}`}</p>}
    </section>
  );
}

export function ReviewJobReport({ node }: { node: GraphNode }) {
  const report = node.job_review;
  if (!report) return null;
  return (
    <section className="job-result">
      <h3>{report.verdicts ? "Решение арбитра" : "Результат ревьюера"}</h3>
      {report.assessment && <p className="job-summary">{report.assessment}</p>}
      {!!report.checks?.length && (
        <details>
          <summary>Покрытие ревью · {report.checks.length}</summary>
          {report.checks.map((check) => (
            <div key={check.name}>
              <h4>{label(check.name)} · {label(check.status)}</h4>
              <p>{check.reason}</p>
              {check.refs.map((ref, index) => (
                <div key={index}><code>{ref.path}:{ref.line} {ref.symbol}</code></div>
              ))}
            </div>
          ))}
        </details>
      )}
      {!!report.findings?.length && <ul>{report.findings.map((finding, index) => (
        <li key={index}>{finding.title}{finding.location && <div className="muted"><code>{finding.location}</code></div>}</li>
      ))}</ul>}
      {report.verdicts && <p>{verdictText(report.verdicts)}</p>}
    </section>
  );
}

function duration(from: string | undefined, to: number) {
  if (!from) return undefined;
  const seconds = Math.max(0, Math.floor((to - Date.parse(from)) / 1000));
  if (!Number.isFinite(seconds)) return undefined;
  const h = Math.floor(seconds / 3600);
  const m = Math.floor((seconds % 3600) / 60);
  const s = seconds % 60;
  return h > 0 ? `${h} ч ${m} мин` : m > 0 ? `${m} мин ${s} с` : `${s} с`;
}

function AuthorFeedback({ run }: { run: Run }) {
  const findings = readReviewFeedback(run.feedback)?.findings ?? [];
  if (findings.length === 0) return null;
  return (
    <details className="work-objectives" open>
      <summary>Замечания к доработке · {findings.length}</summary>
      <ul>{findings.map((finding, index) => <li key={finding.id ?? index}>{finding.title}</li>)}</ul>
    </details>
  );
}

function Events({ events }: { events: WorkEvent[] }) {
  return (
    <ul className="work-events">
      {events.map(({ id, title, detail, failed }) => (
        <li className={failed ? "failed" : undefined} key={id}>
          <div className="work-event-marker" aria-hidden="true" />
          <div>
            <strong>{title}</strong>
            {detail && <pre>{detail}</pre>}
          </div>
        </li>
      ))}
    </ul>
  );
}

export function JobActivity({ run, job, historical, showRound }: { run: Run; job: Job; historical: boolean; showRound: boolean }) {
  const running = job.status === "running" && !historical;
  const [now, setNow] = useState(Date.now);
  useEffect(() => {
    if (!running) return;
    const timer = window.setInterval(() => setNow(Date.now()), 1000);
    return () => window.clearInterval(timer);
  }, [running]);
  const log = useQuery({
    queryKey: ["job-activity", run.id, job.id, job.attempt_id],
    queryFn: () => api<ArtifactPage>(`/runs/${run.id}/jobs/${job.id}/log`),
    enabled: !historical && (running || Boolean(job.finished_at)),
    refetchInterval: running ? 1500 : false,
  });
  const { active, recent } = useMemo(() => summarizeJobLog(log.data?.content ?? ""), [log.data?.content]);
  const elapsed = duration(job.started_at, job.finished_at ? Date.parse(job.finished_at) : now);
  const last = log.data?.updated_at ? new Date(log.data.updated_at) : undefined;
  const model = (run.profile.models as Record<string, { model?: string; reasoning_effort?: string }> | undefined)?.[job.role];
  const modelLabel = [model?.model, model?.reasoning_effort].filter(Boolean).join(" · ");

  return (
    <section className="work-activity" aria-label="Активность работы">
      {(running || reviewRoles.includes(job.role) || job.role === "adjudicator") && <p className="work-purpose">{rolePurpose[job.role]}</p>}
      <dl className="job-metrics">
        {showRound && job.round ? <div><dt>{job.role === "planner" ? "Раунд ревью" : "Раунд"}</dt><dd>{job.round}</dd></div> : null}
        <div><dt>Попытки модели</dt><dd>{job.attempts} из {job.attempt_limit}</dd></div>
        {running || job.finished_at ? (
          <div><dt>{running ? "В работе" : "Длительность"}</dt><dd>{elapsed ?? "—"}</dd></div>
        ) : null}
        {modelLabel && <div><dt>Модель</dt><dd>{modelLabel}</dd></div>}
      </dl>
      {!historical && (
        <div className="activity-feed">
          <div className="activity-heading">
            <h3><Icon name="activity" /> {running ? "Активность" : "Последние действия"}</h3>
            {last && log.data?.size ? (
              <time dateTime={last.toISOString()}>
                Вывод в {last.toLocaleTimeString("ru", { hour: "2-digit", minute: "2-digit", second: "2-digit" })}
              </time>
            ) : null}
          </div>
          {log.error && <p className="muted small">Не удалось прочитать лог работы.</p>}
          {running && active.length > 0 && <div className="activity-current"><Events events={active} /></div>}
          {recent.length > 0 ? <Events events={recent} /> : (
            <p className="muted small">
              {log.isFetching ? "Читаем журнал…" : running ? "Ждём следующего события от провайдера." : "События в журнале отсутствуют."}
            </p>
          )}
        </div>
      )}
      {running && job.role === "author" && <AuthorFeedback run={run} />}
    </section>
  );
}

export function CurrentStageDetails({ run }: { run: Run }) {
  if (run.stop) {
    return (
      <div className="stage-current-detail">
        <h3>Сейчас работы не выполняются</h3>
        <p>{run.stop.message}</p>
        {run.stop.category === "budget_exhausted" && <p>Чтобы продолжить, нажми «Расширить бюджет».</p>}
        {run.phase === "implement" && <AuthorFeedback run={run} />}
      </div>
    );
  }
  return null;
}
