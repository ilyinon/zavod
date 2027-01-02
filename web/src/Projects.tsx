import { useRef, useState } from "react";
import { useMutation, useQueryClient } from "@tanstack/react-query";
import { api, type Project, type ProjectTask } from "./api";
import { Icon } from "./Icon";

const modes = {
  local: ["Local", "Git или GitHub"],
  project: ["Project", "Jira и GitLab"],
  workspace: ["Workspace", "Несколько репозиториев"],
} as const;

export function Projects({projects, onCreate}: {projects: Project[]; onCreate: () => void}) {
  return <main className="projects-home">
    <div className="projects-heading">
      <div><h1>Проекты</h1><p className="muted">Выбери проект, чтобы открыть его задачи.</p></div>
      <button className="primary" onClick={onCreate}><Icon name="plus"/>Создать проект</button>
    </div>
    {!projects.length && <section className="project-welcome">
      <Icon name="layers" size={32}/>
      <h2>Создай первый проект</h2>
      <p>Сохрани репозиторий и базовую ветку один раз. Задачи можно добавить позже.</p>
    </section>}
    <div className="project-grid">
      {projects.map(p => <a className="project-card" href={"#project/"+p.id} key={p.id}>
        <span className="project-kind"><Icon name={p.mode==="workspace" ? "layers" : "branch"}/>{modes[p.mode][0]}</span>
        <h2>{p.name}</h2>
        <span className="muted">{p.components?.join(" · ") ?? p.repo}</span>
        <footer><span>Задачи · {p.task_count}</span><span>{p.base}</span><Icon name="arrow"/></footer>
      </a>)}
    </div>
    <a href="#project/archive" className="archive-link"><Icon name="history"/>Без проекта <span>Прежние запуски и CLI</span></a>
  </main>;
}

export function NewProject({created}: {created: (id: string) => void}) {
  const cache = useQueryClient();
  const [mode, setMode] = useState<Project["mode"]>("local");
  const id = useRef(crypto.randomUUID());
  const save = useMutation({
    mutationFn: async (fields: FormData) => {
      const file = fields.get("config");
      let config: unknown;
      if (file instanceof File && file.name) {
        try { config = JSON.parse(await file.text()); }
        catch { throw new Error("Проверь JSON в файле проекта."); }
        if (!config || typeof config !== "object" || Array.isArray(config)) throw new Error("Нужен JSON-объект.");
      }
      const settings = mode === "workspace" ? {workspace:config} :
        {repo:fields.get("repo"), base:fields.get("base"), profile:config};
      return api<Project>("/projects", {id:id.current, name:fields.get("name"), mode, ...settings});
    },
    onSuccess: async p => {
      await cache.invalidateQueries({queryKey:["projects"]});
      created(p.id);
    },
  });
  return <form onSubmit={e => {e.preventDefault(); save.mutate(new FormData(e.currentTarget));}}>
    <label>Название проекта<input name="name" required maxLength={100} placeholder="Например, Платформа заказов"/></label>
    <div className="project-modes" role="group" aria-label="Тип проекта">
      {(Object.keys(modes) as Project["mode"][]).map(k =>
        <button key={k} type="button" disabled={save.isPending} aria-pressed={mode===k} onClick={()=>{setMode(k);save.reset();}}>
          <strong>{modes[k][0]}</strong><small>{modes[k][1]}</small>
        </button>)}
    </div>
    {mode !== "workspace" && <>
      <label>Репозиторий<input name="repo" required placeholder="/Users/dev/projects/api"/></label>
      <label>Базовая ветка<input name="base" required defaultValue="HEAD"/></label>
    </>}
    {mode === "local" ? <>
      <p className="muted">По умолчанию проверка проекта — <code>go test ./...</code> на хосте. Для других проверок или GitHub загрузи профиль.</p>
      <details className="profile-options"><summary>Профиль проекта · необязательно</summary>
        <label>Файл профиля JSON<input type="file" key="local" name="config" accept=".json,application/json"/></label>
      </details>
    </> : <>
      <label>{mode === "workspace" ? "Манифест Workspace" : "Профиль проекта с Jira"}
        <input type="file" key={mode} name="config" required accept=".json,application/json"/>
      </label>
      <p className="muted">{mode === "workspace" ? "Укажи абсолютные пути к репозиториям и профилям на хосте контроллера. Задача и разрешение на публикацию из файла не сохраняются." : "Завод загрузит описание и документы из Jira при запуске задачи."}</p>
    </>}
    <p className="model-help">Создание проекта не запускает агентов. Модель выбирается перед запуском задачи.</p>
    {save.error && <p className="error" role="alert">{save.error.message}</p>}
    <button className="primary" disabled={save.isPending}>{save.isPending ? "Сохранение…" : "Сохранить проект"}</button>
  </form>;
}

export function NewTask({project,created}: {project:Project; created:(id:string)=>void}) {
  const id = useRef(crypto.randomUUID());
  const [issue,setIssue] = useState(false);
  const cache = useQueryClient();
  const save = useMutation({
    mutationFn: (fields: FormData) => api<ProjectTask>("/projects/"+project.id+"/tasks", {
      id:id.current, key:fields.get("key"), task_text:fields.get("text") ?? undefined,
      github_issue:issue ? Number(fields.get("issue")) : undefined,
    }),
    onSuccess: async t => {
      await cache.invalidateQueries();
      created(t.id);
    },
  });
  return <form onSubmit={e=>{e.preventDefault();save.mutate(new FormData(e.currentTarget));}}>
    <p className="muted">Проект · {project.name}</p>
    <label>{project.jira ? "Ключ Jira" : "Ключ задачи"}<input required name="key" maxLength={80} placeholder="OPS-142"/></label>
    {project.forge === "GitHub" && <label className="checkbox"><input type="checkbox" checked={issue}
      onChange={e=>setIssue(e.target.checked)}/>Импортировать GitHub Issue</label>}
    {project.jira ? <p className="muted">Требования загрузятся из Jira перед выполнением.</p> :
      issue ? <label>Номер Issue<input required type="number" name="issue" min={1}/></label> :
      <label>Описание задачи<textarea name="text" required rows={6} placeholder="Что изменить и как проверить результат"/></label>}
    <p className="muted">Задача сохранится как черновик. Запустить её можно отдельно.</p>
    {save.error && <p role="alert" className="error">{save.error.message}</p>}
    <button type="submit" className="primary" disabled={save.isPending}>Создать задачу</button>
  </form>;
}
