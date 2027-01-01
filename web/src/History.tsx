import { useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { api, label, type Event, type Run } from "./api";
import { Badge } from "./Badge";
import { readReviewFeedback } from "./reviewFeedback";

type Review = {
  status: string;
  findings?: { id: string; title: string; location: string; verdict?: string; blocking?: boolean }[];
};

type Round = {
  number: number;
  sequence: number;
  updated_at: string;
  after_review?: number;
  works?: { id: string; status: string; title?: string; summary?: string; error?: string }[];
  checks?: string;
  review?: Review;
};

type HistoryProps = {
  run: Run;
  actionLabels: Record<string, string>;
  onSequence: (sequence: number) => void;
};

const reviewOutcomes: Record<string, string> = { accepted: "Принято", rework: "Возврат на доработку" };

function ReviewResult({ review, expanded }: { review: Review; expanded: boolean }) {
  const findings = review.findings ?? [];
  const ordered = [...findings].sort((a, b) => Number(Boolean(b.blocking)) - Number(Boolean(a.blocking)));
  const outcome = reviewOutcomes[review.status];
  return (
    <section className="history-step">
      <div className="history-step-heading">
        <h4>Ревью кода</h4>
        {outcome ? <span className="history-review-outcome">{outcome}</span> : <Badge status={review.status} />}
      </div>
      {findings.length > 0 && (
        <details className="history-findings" open={expanded || undefined}>
          <summary>Что нашли · {findings.length}</summary>
          <ul>
            {ordered.map((finding) => (
              <li key={finding.id}>
                <strong>{finding.title}</strong>
                <div className="history-finding-meta">
                  {finding.blocking ? <span>К исправлению</span> : finding.verdict && <span>{label(finding.verdict)}</span>}
                  {finding.location && <code>{finding.location}</code>}
                </div>
              </li>
            ))}
          </ul>
        </details>
      )}
    </section>
  );
}

export function History({ run, actionLabels, onSequence }: HistoryProps) {
  const [visible, setVisible] = useState(6);
  const [showEvents, setShowEvents] = useState(false);
  const history = useQuery({
    queryKey: ["run-rounds", run.id],
    queryFn: () => api<Round[]>(`/runs/${run.id}/history`),
  });
  const rounds = history.data ?? [];
  const latestReviewed = rounds.find((round) => round.review?.findings?.length);
  const currentFindings = run.status === "running" && run.phase === "implement"
    ? readReviewFeedback(run.feedback)?.findings ?? []
    : [];
  return (
    <div className="run-history">
      <header className="history-now">
        <h3>Ход работы</h3>
        <div>
          <strong>{run.status === "running" ? `Сейчас · ${label(run.phase)}` : label(run.phase)}</strong>
          <Badge status={run.status} />
        </div>
      </header>
      {history.error && <p role="alert" className="error">{history.error.message}</p>}
      {history.isPending && <p role="status" className="muted">Загрузка истории…</p>}
      {history.isSuccess && rounds.length === 0 && <p className="muted">Раунды появятся, когда начнётся реализация.</p>}
      <div className="history-rounds">
        {rounds.slice(0, visible).map((round) => (
          <article className="history-round" key={round.number}>
            <header className="history-round-heading">
              <h3>Раунд {round.number}</h3>
              <time dateTime={round.updated_at}>{new Date(round.updated_at).toLocaleString("ru", {
                day: "numeric", month: "short", hour: "2-digit", minute: "2-digit",
              })}</time>
              <button className="quiet-button" onClick={() => onSequence(round.sequence)}>Срез #{round.sequence}</button>
            </header>
            {round.works?.length ? (
              <section className="history-step">
                <h4>{round.after_review ? `Доработка после ревью ${round.after_review}` : "Реализация"}</h4>
                {round.works.map((work) => (
                  <div className="history-work" key={work.id}>
                    <div className="history-step-heading">
                      {work.title && <strong>{work.title}</strong>}
                      <Badge status={work.status} />
                    </div>
                    {work.summary && <p>{work.summary}</p>}
                    {round === rounds[0] && ["pending", "running"].includes(work.status) && currentFindings.length > 0 && (
                      <p className="muted">{currentFindings[0].title}{currentFindings.length > 1 ? ` и ещё ${currentFindings.length - 1}` : ""}</p>
                    )}
                    {work.error && <p className="error">{work.error}</p>}
                  </div>
                ))}
              </section>
            ) : null}
            {round.checks && (
              <section className="history-step history-step-heading">
                <h4>Проверки</h4>
                {round.checks === "succeeded" ? <span className="history-review-outcome">Пройдены</span> : <Badge status={round.checks} />}
              </section>
            )}
            {round.review && <ReviewResult review={round.review} expanded={round === latestReviewed} />}
          </article>
        ))}
      </div>
      {rounds.length > visible && <button onClick={() => setVisible(visible + 6)}>Показать предыдущие раунды</button>}
      <details className="history-journal" onToggle={(event) => setShowEvents(event.currentTarget.open)}>
        <summary>Технический журнал</summary>
        {showEvents && <TechnicalHistory run={run} actionLabels={actionLabels} onSequence={onSequence} />}
      </details>
    </div>
  );
}

function TechnicalHistory({ run, actionLabels, onSequence }: HistoryProps) {
  const [after, setAfter] = useState(0);
  const [previous, setPrevious] = useState<number[]>([]);
  const events = useQuery({
    queryKey: ["history", run.id, after],
    queryFn: () => api<Event[]>(`/events?scope=${run.id}&once=1&after=${after}&limit=200`),
    gcTime: 0,
  });
  const entries = events.data ?? [];
  return (
    <>
      {events.error && <p role="alert" className="error">{events.error.message}</p>}
      {[...entries].reverse().map((event) => {
        const control = event.type === "control.recorded"
          ? (event.data as { action: string; params: { reason?: string } })
          : undefined;
        return (
          <div className="history-event" key={event.sequence}>
            <time dateTime={event.occurred_at}>{new Date(event.occurred_at).toLocaleTimeString("ru")}</time>
            <span>{control ? actionLabels[control.action] ?? control.action : event.type}</span>
            {control?.params.reason && <span className="muted">{control.params.reason}</span>}
            {["run.created", "run.changed", "control.applied"].includes(event.type) && (
              <button onClick={() => onSequence(event.sequence)}>Срез #{event.sequence}</button>
            )}
          </div>
        );
      })}
      <div className="actions">
        {previous.length > 0 && (
          <button onClick={() => {
            setAfter(previous.at(-1) ?? 0);
            setPrevious(previous.slice(0, -1));
          }}>Предыдущая страница</button>
        )}
        {entries.length === 200 && (
          <button onClick={() => {
            setPrevious([...previous, after]);
            setAfter(entries.at(-1)!.sequence);
          }}>Следующая страница</button>
        )}
      </div>
    </>
  );
}
