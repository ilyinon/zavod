import { useEffect, useRef, type ReactNode } from "react";
import { useQuery } from "@tanstack/react-query";
import { api, label, type Graph, type GraphNode, type Run } from "./api";
import { Badge } from "./Badge";
import { ChecksDetails } from "./ChecksDetails";
import { Icon } from "./Icon";
import { PreparationDetails } from "./PreparationDetails";
import { describeWork, reviewRoles, type ReviewRound } from "./WorkDetails";

const gateLabels: Record<string, string> = {
  "gate-plan": "Принятый план",
  "gate-human_plan": "Одобрение плана",
  "gate-checks": "Результат проверок",
  "gate-code": "Принятое ревью кода",
  "gate-workspace": "Общие проверки Workspace",
  "gate-publication": "Подтверждение доставки",
};
const reviewOrder = [...reviewRoles, "test_generator", "adjudicator"];

function nodeLabel(node: GraphNode) {
  return gateLabels[node.id] ?? label(node.label);
}

export default function GraphView({
  run,
  sequence,
  selected,
  onSelect,
  renderInspector,
}: {
  run: Run;
  sequence?: number;
  selected?: string;
  onSelect: (id?: string) => void;
  renderInspector: (node: GraphNode, review?: ReviewRound) => ReactNode;
}) {
  const query = useQuery({
    queryKey: ["graph", run.id, sequence],
    queryFn: () =>
      api<Graph>(
        `/runs/${run.id}/graph${sequence === undefined ? "" : `?at_sequence=${sequence}`}`,
      ),
  });
  const inspector = useRef<HTMLDivElement>(null);
  const track = useRef<HTMLOListElement>(null);
  const nodes = query.data?.nodes;
  const stages = nodes?.filter((node) => node.kind === "stage") ?? [];
  const active = stages.find((stage) => !["succeeded", "pending"].includes(stage.status));
  const detail = nodes?.find((node) => node.id === selected);
  const stage = stages.find((stage) => stage.id === detail?.stage) ?? active ?? stages[0];
  const stageID = stage?.id;

  useEffect(() => {
    const rail = track.current;
    const button = rail?.querySelector('button[aria-pressed="true"]');
    if (!rail || !button) return;
    const bounds = rail.getBoundingClientRect();
    const item = button.getBoundingClientRect();
    if (item.left < bounds.left) rail.scrollLeft += item.left - bounds.left - 3;
    if (item.right > bounds.right) rail.scrollLeft += item.right - bounds.right + 3;
  }, [stageID, run.id, sequence]);

  if (query.error)
    return <p role="alert" className="error">{query.error.message}</p>;
  if (!nodes) return <p role="status">Загрузка графа…</p>;
  if (!stage) return null;

  const children = nodes.filter((node) => node.stage === stage.id && node.kind !== "stage");
  const findings = children.filter((node) => node.kind === "finding");
  const decisions = new Map(
    children.filter((node) => node.kind === "decision").map((node) => [node.finding_id, node]),
  );
  const work = children.filter((node) => node.kind === "job").sort((left, right) =>
    Number(right.status === "running") - Number(left.status === "running") ||
    (right.started_at ?? "").localeCompare(left.started_at ?? ""),
  );
  const isReview = stage.id === "code_review" || stage.id === "plan_review";
  const byRound = new Map<number, GraphNode[]>();
  if (isReview) {
    if (stage.round) byRound.set(stage.round, []);
    for (const job of work) {
      const number = job.round ?? 0;
      if (!byRound.has(number)) byRound.set(number, []);
      byRound.get(number)!.push(job);
    }
  }
  const [latestReview, ...previousReviews] = [...byRound]
    .sort(([left], [right]) => right - left)
    .map(([number, jobs]) => ({
      number,
      jobs: jobs.sort((left, right) => reviewOrder.indexOf(left.label) - reviewOrder.indexOf(right.label)),
    }));
  const selectedReview = previousReviews.find((round) => round.jobs.some((job) => job.id === detail?.id));
  const evidence = children.filter((node) => node.kind === "gate");
  const activeJob = !isReview && sequence === undefined && stage.id === active?.id && run.status === "running"
    ? work.find((node) => node.status === "running")
    : undefined;
  const inspected = detail ?? activeJob ?? stage;
  const prepare = stage.id === "prepare";
  const checks = stage.id === "checks";
  const standalone = prepare || (checks && inspected.kind === "stage");
  const stageHeading = (
    <div className={prepare ? "stage-heading prepare-heading" : "stage-heading"}>
      <h2>{nodeLabel(stage)}</h2>
      {(prepare || stage.id === active?.id) && <Badge status={stage.status} />}
      {active && stage.id !== active.id && (
        <button className="quiet-button" onClick={() => onSelect()}>
          К текущему этапу <Icon name="arrow" size={15} />
        </button>
      )}
    </div>
  );

  function nodeButton(node: GraphNode) {
    const decision = node.kind === "finding" ? decisions.get(node.finding_id) : undefined;
    const work = node.kind === "job" ? describeWork(node, run, sequence !== undefined) : undefined;
    const status = node.job_outcome ?? node.status;
    return (
      <button
        key={node.id}
        className="graph-item"
        aria-pressed={inspected.id === node.id}
        onClick={() => {
          onSelect(node.id);
          if (window.matchMedia("(max-width: 800px)").matches) {
            inspector.current?.scrollIntoView({ block: "start" });
          }
        }}
      >
        <span className={`graph-item-icon ${status}`}>
          <Icon name={status === "clarification_required" ? "alert" : node.kind === "job" ? "activity" : node.kind === "gate" ? "check" : "review"} />
        </span>
        <span className="graph-item-copy">
          <span className="graph-item-title">{work?.title ?? nodeLabel(node)}</span>
          {work?.summary && (
            <span className="graph-item-summary">{work.summary}</span>
          )}
          {decision && <small>Арбитр · {label(decision.status)}</small>}
          {node.kind === "job" && (
            <small>
              {[
                label(node.label),
                !isReview && node.round && status !== "clarification_required" && `Раунд${node.label === "planner" ? " ревью" : ""} ${node.round}`,
                node.started_at && new Date(node.started_at).toLocaleTimeString("ru", { hour: "2-digit", minute: "2-digit" }),
              ].filter(Boolean).join(" · ")}
            </small>
          )}
        </span>
        <Badge status={status} />
        <span className="graph-item-arrow"><Icon name="chevron" size={15} /></span>
      </button>
    );
  }

  const content = prepare ? (
    <section className="stage-content" aria-label="Содержимое этапа">
      {stageHeading}
      <PreparationDetails run={run} stage={stage} sequence={sequence} />
    </section>
  ) : (
    <section className="stage-content" aria-label="Содержимое этапа">
      {stageHeading}
      {checks && <ChecksDetails run={run} sequence={sequence} />}
      {latestReview && (
        <div className="stage-group">
          <h3>{stage.status === "running" && stage.round === latestReview.number ? "Текущий раунд" : "Раунд"} {latestReview.number || ""}</h3>
          {latestReview.jobs.length > 0 ? (
            <div className="graph-items">{latestReview.jobs.map(nodeButton)}</div>
          ) : <p className="muted">Контроллер готовит работы ревьюеров.</p>}
          {previousReviews.length > 0 && (
            <details className="review-rounds" key={stage.id} open={Boolean(selectedReview) || undefined}>
              <summary>Предыдущие раунды · {previousReviews.length}</summary>
              {previousReviews.map((round) => (
                <details key={round.number} open={selectedReview === round || undefined}>
                  <summary>Раунд {round.number || "без номера"} · {round.jobs.length} работ</summary>
                  <div className="graph-items">{round.jobs.map(nodeButton)}</div>
                </details>
              ))}
            </details>
          )}
        </div>
      )}
      {!isReview && work.length > 0 && (
        <div className="stage-group">
          <h3>Работы <span>{work.length}</span></h3>
          <div className="graph-items">{work.map(nodeButton)}</div>
        </div>
      )}
      {findings.length > 0 && (
        <details className="stage-group findings-group" key={stage.id} open={detail?.kind === "finding" || undefined}>
          <summary>Замечания <span>{findings.length}</span></summary>
          <div className="graph-items">{findings.map(nodeButton)}</div>
        </details>
      )}
      {!checks && evidence.length > 0 && (
        <div className="stage-group">
          <h3>Доказательства <span>{evidence.length}</span></h3>
          <div className="graph-items">{evidence.map(nodeButton)}</div>
        </div>
      )}
      {!checks && children.length === 0 && (
        <p className="muted">На этом этапе пока нет сохранённых работ или доказательств.</p>
      )}
    </section>
  );

  return (
    <div className="workflow">
      <div className="workflow-overview">
        <ol className="stage-track" ref={track} aria-label="Этапы запуска">
          {stages.map((item) => (
            <li key={item.id}>
              <button
                className={`stage-button ${item.status}`}
                aria-current={item.id === active?.id ? "step" : undefined}
                aria-pressed={item.id === stage.id}
                onClick={() => onSelect(item.id)}
              >
                <span className="stage-marker" aria-hidden="true">
                  {["succeeded", "verified_local", "delivered", "already_fixed"].includes(item.status)
                    ? <Icon name="check" size={17} />
                    : ["attention_required", "failed", "interrupted"].includes(item.status)
                      ? <Icon name="alert" size={16} />
                      : item.status === "running" ? <Icon name="activity" size={17} /> : null}
                </span>
                <span className="stage-name">{nodeLabel(item)}</span>
                <span className="stage-status">{label(item.status)}</span>
              </button>
            </li>
          ))}
        </ol>
      </div>
      {standalone ? content : (
        <div className="stage-workspace">
          {content}
          <div className="inspector-wrap" ref={inspector}>{renderInspector(inspected, latestReview)}</div>
        </div>
      )}
    </div>
  );
}
