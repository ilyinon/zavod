import { useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { api, type Run } from "./api";
import { ArtifactView } from "./ArtifactView";
import { Badge } from "./Badge";
import { Icon } from "./Icon";

type Command = { id: string; argv: string[] };

type CheckReport = {
  run_id: string;
  command: Command;
  candidate_sha: string;
  result: { exit_code: number; category: string; truncated: boolean; duration: number };
};

function CheckResult({ id, runId, sha, rejected = false }: { id: string; runId: string; sha: string; rejected?: boolean }) {
  const [open, setOpen] = useState(false);
  const query = useQuery({
    queryKey: ["check-report", id],
    queryFn: () => api<CheckReport>(`/artifacts/${id}?view=check`),
    staleTime: "static",
  });
  if (query.error) return <p role="alert" className="error">{query.error.message}</p>;
  if (!query.data) return <p role="status" className="muted small">Загрузка результата…</p>;
  const report = query.data;
  if (report.run_id !== runId || report.candidate_sha !== sha) {
    return <p role="alert" className="error">Сохранённый отчёт относится к другой версии кода.</p>;
  }
  const { result } = report;
  const passed = !rejected && result.category === "success" && result.exit_code === 0 && !result.truncated;
  const metrics = [
    result.category && `Код выхода ${result.exit_code}`,
    result.duration > 0 && `${(result.duration / 1e9).toLocaleString("ru", { maximumFractionDigits: 1 })} с`,
  ].filter(Boolean).join(" · ");
  return (
    <details className="check-result" onToggle={(event) => setOpen(event.currentTarget.open)}>
      <summary aria-label={`Вывод команды ${report.command.argv.join(" ")}`}>
        <code>{report.command.argv.join(" ")}</code>
        <Badge status={passed ? "check_passed" : "failed"} />
        {metrics && <span className="check-result-meta">{metrics}</span>}
        <span className="check-result-toggle">Вывод команды <Icon name="chevron" size={14} /></span>
      </summary>
      {open && (
        <>
          {result.truncated && <p className="error">Вывод усечён.</p>}
          <ArtifactView id={id} view="check_output" />
        </>
      )}
    </details>
  );
}

export function ChecksDetails({ run: liveRun, sequence }: { run: Run; sequence?: number }) {
  const historical = useQuery({
    queryKey: ["run-history", liveRun.id, sequence],
    queryFn: () => api<Run>(`/runs/${liveRun.id}?at_sequence=${sequence}`),
    enabled: sequence !== undefined,
  });
  const run = sequence === undefined ? liveRun : historical.data;
  if (!run) {
    return historical.error
      ? <p role="alert" className="error">{historical.error.message}</p>
      : <p role="status">Загрузка исторического среза…</p>;
  }

  const gate = run.gates.checks;
  const sha = run.candidate_sha;
  const issue = run.phase === "checks" ? run.stop?.message || run.check_failure : undefined;
  const failedArtifact = issue?.match(/; artifact ([0-9a-f-]{36})(?=\s|$)/i)?.[1];
  const current = gate?.sha === sha;
  const running = run.phase === "checks" && run.status === "running" && !issue && !current;
  const commands = run.profile.checks as { before?: Command[]; required?: Command[]; after?: Command[] } | undefined;
  const groups = [
    { name: "Перед проверками", commands: commands?.before },
    { name: "Обязательные проверки", commands: commands?.required },
    { name: "После проверок", commands: commands?.after },
  ];
  return (
    <>
      {gate && (
        <>
          <div className="check-summary">
            <strong>{current && !issue ? "Проверки сохранённого коммита пройдены" : "Последний сохранённый результат"}</strong>
            <code title={gate.sha}>{gate.sha.slice(0, 12)}</code>
            <time dateTime={gate.observed_at}>{new Date(gate.observed_at).toLocaleString("ru")}</time>
          </div>
          {run.phase === "implement" && run.status === "running" && (
            <p className="muted">Если автор изменит код, контроллер проверит новый коммит.</p>
          )}
          <div className="check-results">
            {gate.artifact_ids.map((id) => <CheckResult key={id} id={id} runId={run.id} sha={gate.sha} />)}
          </div>
        </>
      )}
      {running && <p role="status">Контроллер выполняет проверки коммита <code>{sha.slice(0, 12)}</code>.</p>}
      {issue && <p className="error" role="alert">{issue.split("\n")[0]}</p>}
      {failedArtifact && !gate?.artifact_ids.includes(failedArtifact) && (
        <div className="check-results"><CheckResult key={failedArtifact} id={failedArtifact} runId={run.id} sha={sha} rejected /></div>
      )}
      {!current && !running && !issue && (
        <p className="muted">Для коммита <code>{sha.slice(0, 12)}</code> пока нет сохранённого результата.</p>
      )}
      {!current && groups.map((group) => group.commands?.length ? (
        <div className="stage-group" key={group.name}>
          <h3>{group.name}</h3>
          <ul className="stage-commands">{group.commands.map((command) => (
            <li key={command.id}><code>{command.argv.join(" ")}</code></li>
          ))}</ul>
        </div>
      ) : null)}
    </>
  );
}
