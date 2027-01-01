type LogItem = {
  id?: string;
  type?: string;
  command?: string;
  changes?: { path?: string; kind?: string }[];
  status?: string;
  exit_code?: number | null;
  text?: string;
  message?: string;
  tool?: string;
  server?: string;
  query?: string;
};

export type WorkEvent = {
  id: string;
  title: string;
  detail?: string;
  failed?: boolean;
};

function compact(value: unknown, limit = 360): string | undefined {
  if (typeof value !== "string") return undefined;
  const line = value.trim();
  if (!line) return undefined;
  return line.length > limit ? line.slice(0, limit) + "…" : line;
}

function displayPath(value?: string) {
  if (typeof value !== "string") return undefined;
  const path = value.replace(/^.*?\/runs\/[^/]+\/(?:work\/|snapshots\/[^/]+\/)/, "");
  return path.length > 120 ? "…" + path.slice(-119) : path;
}

function itemActivity(item: LogItem, running: boolean): Omit<WorkEvent, "id"> | undefined {
  switch (item.type) {
    case "command_execution": {
      const failed = item.status === "failed" || (typeof item.exit_code === "number" && item.exit_code !== 0);
      return {
        title: running ? "Выполняется команда" : failed ? "Команда завершилась с ошибкой" : "Команда завершилась",
        detail: compact(item.command),
        failed: !running && failed,
      };
    }
    case "file_change": {
      const changes = Array.isArray(item.changes) ? item.changes : [];
      const paths = changes.slice(0, 4).flatMap((change) => displayPath(change?.path) ?? []);
      return {
        title: running ? "Редактируются файлы" : item.status === "failed" ? "Правка файлов не удалась" : "Файлы изменены",
        detail: paths.length > 0 ? paths.join("\n") + (changes.length > paths.length ? "\n…" : "") : undefined,
        failed: !running && item.status === "failed",
      };
    }
    case "mcp_tool_call":
      return {
        title: running ? "Вызов инструмента" : item.status === "failed" ? "Инструмент вернул ошибку" : "Инструмент ответил",
        detail: [compact(item.server, 80), compact(item.tool, 80)].filter(Boolean).join(" / ") || undefined,
        failed: !running && item.status === "failed",
      };
    case "web_search":
      return { title: running ? "Поиск в интернете" : "Поиск завершён", detail: compact(item.query) };
    case "agent_message":
      return running ? undefined : { title: "Сообщение модели", detail: compact(item.text) };
    case "error":
      return running ? undefined : { title: "Сообщение Codex", detail: compact(item.message) };
    default:
      return undefined;
  }
}

export function summarizeJobLog(content: string) {
  const active = new Map<string, WorkEvent>();
  const recent: WorkEvent[] = [];
  for (const [index, line] of content.split("\n").entries()) {
    if (!line.trimStart().startsWith("{")) continue;
    let event: { type?: string; item?: LogItem; message?: unknown; error?: { message?: unknown } };
    try {
      event = JSON.parse(line);
    } catch {
      // The response can begin or end in the middle of a JSONL event.
      continue;
    }
    if (event.type === "turn.started" || event.type === "turn.completed" || event.type === "turn.failed") {
      active.clear();
      if (event.type === "turn.failed") {
        recent.push({ id: `event-${index}`, title: "Работа завершилась с ошибкой", detail: compact(event.error?.message), failed: true });
      }
      continue;
    }
    if (event.type === "error") {
      recent.push({ id: `event-${index}`, title: "Ошибка провайдера", detail: compact(event.message), failed: true });
      continue;
    }
    const item = event.item;
    if (!item?.id) continue;
    if (event.type === "item.completed") {
      active.delete(item.id);
      const result = itemActivity(item, false);
      if (result) recent.push({ id: `${item.id}-${index}`, ...result });
    } else if (event.type === "item.started" || event.type === "item.updated") {
      if (item.status === "completed" || item.status === "failed") {
        active.delete(item.id);
        continue;
      }
      const progress = itemActivity(item, true);
      if (progress) active.set(item.id, { id: item.id, ...progress });
    }
  }
  return { active: [...active.values()].slice(-4).reverse(), recent: recent.slice(-5).reverse() };
}
