import { useState } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { api } from "./api";
import { Icon } from "./Icon";

type Model = {
  kind: "chatgpt" | "local";
  model: string;
  base_url?: string;
  use_key?: boolean;
};
type Entry = Model & { id: string; active: boolean };
const path = "/settings/models";
const queryKey = [path];

export function useModels() {
  return useQuery({ queryKey, queryFn: () => api<Entry[]>(path) });
}

function title(m: Model) {
  if (m.kind === "local") return m.model + " · " + m.base_url;
  return m.model === "auto" ? "ChatGPT · выбор Codex" : m.model + " · ChatGPT";
}

export function ModelPicker({ entries, value, select, configure, allowProfile }: {
  entries: Entry[];
  value: string;
  select: (id: string) => void;
  configure: () => void;
  allowProfile: boolean;
}) {
  return <div className="model-picker">
    <label>Модель
      <select value={value} onChange={e => select(e.target.value)}>
        {value && !entries.some(m => m.id === value) && <option value={value} disabled>Модель удалена</option>}
        {entries.map(m => <option key={m.id} value={m.id}>
          {title(m)}{m.active ? " · по умолчанию" : ""}
        </option>)}
        <option value="" disabled={!allowProfile}>{allowProfile ? "Из профиля проекта" : "Выбери модель"}</option>
      </select>
    </label>
    <button type="button" onClick={configure}>{entries.length ? "Настроить" : "Подключить модель"}</button>
  </div>;
}

export function ModelSettings({ onChange }: { onChange?: (id: string) => void }) {
  const cache = useQueryClient();
  const models = useModels();
  const [kind, setKind] = useState<Model["kind"]>("chatgpt");
  const [url, setURL] = useState("http://127.0.0.1:8080/v1");
  const [useKey, setKey] = useState(false);
  const [local, setLocal] = useState("");
  const [cloud, setCloud] = useState("");
  const localServer = {kind: "local" as const, base_url: url.trim(), use_key: useKey};
  const save = useMutation({
    mutationFn: (data: {activate: Model} | {remove: string}) => api<Entry[]>(path, data),
    onSuccess: (entries, data) => {
      cache.setQueryData(queryKey, entries);
      const active = entries.find(m => m.active);
      if ("activate" in data && active) onChange?.(active.id);
    },
  });
  const discover = useMutation({
    mutationFn: () => api<string[]>(path + "/discover", localServer),
    onSuccess: ids => setLocal(ids.includes(local) ? local : ids[0]),
  });
  const busy = save.isPending || discover.isPending;
  function resetServer() {
    discover.reset();
    save.reset();
    setLocal("");
  }
  const error = save.error ?? discover.error ?? models.error;
  return <>
    <p className="muted small">Активная модель выбирается для новых запусков. Текущие задачи сохраняют свои настройки.</p>
    <div className="model-list">
      {models.data?.map(({id, active, ...m}) =>
        <div className="saved-model" key={id}>
          <div><strong>{m.kind === "chatgpt" && m.model === "auto" ? "Выбор Codex" : m.model}</strong>
            <small>{m.base_url ?? "ChatGPT · Codex CLI"}{m.use_key && " · с ключом"}</small>
          </div>
          {active ? <span className="active-model"><Icon name="check" size={14}/> Активна</span> :
            <button disabled={busy} onClick={() => save.mutate({activate:m})}>Включить</button>}
          <button disabled={busy} aria-label={"Удалить " + title(m)} title="Удалить подключение"
            onClick={() => save.mutate({remove:id})}>×</button>
        </div>)}
    </div>
    <h3>Подключение модели</h3>
    <div className="project-modes" role="group" aria-label="Провайдер">
      {(["chatgpt","local"] as const).map(k =>
        <button key={k} type="button" disabled={busy} aria-pressed={kind === k}
          onClick={() => { setKind(k); save.reset(); discover.reset(); }}>
          <strong>{k === "chatgpt" ? "ChatGPT" : "Локальная модель"}</strong>
          <small>{k === "chatgpt" ? "Через Codex CLI" : "OpenAI-совместимый API"}</small>
        </button>)}
    </div>
    <form onSubmit={e => {
      e.preventDefault();
      save.mutate({activate: kind === "local" ? {...localServer, model:local.trim()} :
        {kind, model:cloud.trim() || "auto"}});
    }}>
      {kind === "chatgpt" ? <>
        <p className="model-help">На компьютере контроллера выполни <code>codex login</code> и выбери вход через ChatGPT. При подключении завод проверит вход. Ключ API не нужен.</p>
        <label>ID модели Codex · необязательно
          <input value={cloud} disabled={busy} maxLength={256} placeholder="Автоматически через Codex" onChange={e => setCloud(e.target.value)}/>
        </label>
      </> : <>
        <label>Базовый URL
          <input required type="url" value={url} disabled={busy} placeholder="http://127.0.0.1:8080/v1"
            onChange={e => { setURL(e.target.value); resetServer(); }}/>
        </label>
        <label className="checkbox">
          <input type="checkbox" checked={useKey} disabled={busy} onChange={e => { setKey(e.target.checked); resetServer(); }}/>
          Передавать ZAVOD_LOCAL_API_KEY из окружения контроллера
        </label>
        <div className="model-picker">
          <label>ID модели
            <input list="local-models" value={local} onChange={e => setLocal(e.target.value)}
              required maxLength={256} disabled={busy} placeholder="Введи ID или загрузи список"/>
            <datalist id="local-models">{discover.data?.map(id => <option key={id} value={id}/>)}</datalist>
          </label>
          <button type="button" disabled={busy || !url.trim()} onClick={() => { save.reset(); discover.mutate(); }}>
            {discover.isPending ? "Загрузка…" : "Загрузить список"}
          </button>
        </div>
        <p className="muted">{discover.data && "Доступно моделей — " + discover.data.length + ". "}Сервер должен поддерживать Chat Completions, вызовы инструментов и ответы в JSON. Адрес 127.0.0.1 относится к компьютеру контроллера.</p>
      </>}
      {error && <p role="alert" className="error">{error.message}</p>}
      <button className="primary" disabled={busy}>{save.isPending ? "Сохранение…" : "Сохранить и включить"}</button>
    </form>
  </>;
}
