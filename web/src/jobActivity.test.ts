import { expect, it } from "vitest";
import { summarizeJobLog } from "./jobActivity";

it("shows current tools and recent actions using only observable events", () => {
  const content = [
    'fragment of an earlier JSON event',
    '{"type":"turn.started"}',
    '{"type":"item.completed","item":{"id":"r","type":"reasoning","text":"private"}}',
    '{"type":"item.started","item":{"id":"a","type":"command_execution","command":"go test ./..."}}',
    '{"type":"item.completed","item":{"id":"a","type":"command_execution","command":"go test ./...","exit_code":1}}',
    '{"type":"item.completed","item":{"id":"b","type":"file_change","changes":[{"path":"/state/runs/run-id/work/adapter.go"}]}}',
    '{"type":"item.started","item":{"id":"c","type":"command_execution","command":"git diff --stat"}}',
    '{"type":"item.updated","item":{"id":"c","type":"command_execution","command":"git diff --stat","status":"in_progress"}}',
    '{"type":"item.completed","item":',
  ].join("\n");

  const summary = summarizeJobLog(content);
  expect(summary.active).toEqual([{ id: "c", title: "Выполняется команда", detail: "git diff --stat", failed: false }]);
  expect(summary.recent.map(({ title, detail, failed }) => [title, detail, failed])).toEqual([
    ["Файлы изменены", "adapter.go", false],
    ["Команда завершилась с ошибкой", "go test ./...", true],
  ]);
  expect(summarizeJobLog(content + '\n{"type":"turn.completed"}').active).toEqual([]);
});
