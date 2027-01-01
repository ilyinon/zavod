import { useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { api, type Artifact, type GraphNode, type Run } from "./api";
import { ArtifactView } from "./ArtifactView";

const inputNames: Record<string, string> = {
  task: "Текст задачи",
  profile: "Профиль запуска",
  rules: "Правила репозитория",
};

function SavedInput({ artifact }: { artifact: Artifact }) {
  const [open, setOpen] = useState(false);
  const contextFile = artifact.kind.startsWith("context:") ? artifact.kind.slice("context:".length) : undefined;
  const title = contextFile?.split("/").at(-1) ?? inputNames[artifact.kind] ?? artifact.kind;
  return (
    <details onToggle={(event) => setOpen(event.currentTarget.open)}>
      <summary title={contextFile}>{title}</summary>
      {open && <ArtifactView id={artifact.id} />}
    </details>
  );
}

export function PreparationDetails({ run: liveRun, stage, sequence }: { run: Run; stage: GraphNode; sequence?: number }) {
  const historical = useQuery({
    queryKey: ["run-history", liveRun.id, sequence],
    queryFn: () => api<Run>(`/runs/${liveRun.id}?at_sequence=${sequence}`),
    enabled: sequence !== undefined,
  });
  const run = sequence === undefined ? liveRun : historical.data;
  const inputIds = run?.input_artifacts ?? [];
  const artifacts = useQuery({
    queryKey: ["artifacts", liveRun.id],
    queryFn: () => api<Artifact[]>(`/runs/${liveRun.id}/artifacts`),
    enabled: inputIds.length > 0,
  });
  if (!run) {
    return historical.error
      ? <p role="alert" className="error">{historical.error.message}</p>
      : <p role="status">Загрузка исторического среза…</p>;
  }

  const byId = new Map(artifacts.data?.map((artifact) => [artifact.id, artifact]));
  const setup = (run.profile.checks as { setup?: { id: string; argv: string[] }[] } | undefined)?.setup ?? [];
  return (
    <>
      <p className="muted">
        {stage.status === "succeeded"
          ? "ReviewLoop создал отдельную рабочую копию на базовом коммите и перешёл к планированию."
          : "Перед планированием ReviewLoop сохраняет входные данные и готовит отдельную рабочую копию."}
      </p>
      {run.phase === "prepare" && run.stop && <p role="alert" className="error">{run.stop.message}</p>}
      <div className="prepare-grid">
        <section>
          <h3>Рабочая копия</h3>
          <dl className="prepare-facts">
            <div><dt>Исходный репозиторий</dt><dd><code>{run.repo}</code></dd></div>
            {stage.workspace_path && <div><dt>Путь рабочей копии</dt><dd><code>{stage.workspace_path}</code></dd></div>}
            <div><dt>Ветка запуска</dt><dd><code>{run.branch}</code></dd></div>
            <div><dt>Базовый коммит</dt><dd><code>{run.base_sha}</code></dd></div>
          </dl>
          <h3>Команды подготовки</h3>
          {setup.length > 0 ? (
            <ul className="stage-commands">{setup.map((command) => (
              <li key={command.id}><code>{command.argv.join(" ")}</code></li>
            ))}</ul>
          ) : <p className="muted small">В профиле нет команд подготовки.</p>}
        </section>
        <section>
          <h3>Сохранённые входные данные</h3>
          {artifacts.error && <p role="alert" className="error">{artifacts.error.message}</p>}
          {inputIds.length > 0 && artifacts.isPending && <p role="status">Загрузка списка файлов…</p>}
          {inputIds.length === 0 && <p className="muted small">Входные файлы пока недоступны.</p>}
          <div className="prepare-inputs">
            {inputIds.map((id) => {
              const artifact = byId.get(id);
              return artifact ? <SavedInput key={id} artifact={artifact} /> : artifacts.isSuccess
                ? <p key={id} className="muted small">Файл {id.slice(0, 8)} недоступен.</p>
                : null;
            })}
          </div>
        </section>
      </div>
    </>
  );
}
