import { useQuery } from "@tanstack/react-query";
import { api, label } from "./api";

type Counts = {
  attempts: number;
  failed: number;
  unknown_usage_attempts: number;
  input_tokens: number;
  cached_input_tokens: number;
  output_tokens: number;
  estimated_usd: number | null;
  confirmed: number;
  unique_confirmed: number;
  minor: number;
  disproved: number;
};
type Metrics = {
  total: Counts;
  roles: Record<string, Counts>;
  plan_rounds: number;
  code_rounds: number;
  diff?: { files: number; additions: number; deletions: number; binary_files: number };
};

function price(value: number | null) {
  return value === null ? "—" : value.toLocaleString("ru-RU", {
    style: "currency", currency: "USD", maximumFractionDigits: 6,
  });
}

export function AgentMetrics({ id }: { id: string }) {
  const query = useQuery({
    queryKey: ["metrics", id],
    queryFn: () => api<Metrics>(`/runs/${id}/metrics`),
  });
  if (query.isError) return <p role="alert">Не удалось загрузить статистику агентов</p>;
  if (!query.data) return <p role="status">Загрузка статистики…</p>;
  const { total, roles, plan_rounds, code_rounds, diff } = query.data;
  if (!total.attempts) return <p className="muted">Завершённых попыток пока нет</p>;
  return (
    <details className="agent-metrics">
      <summary>
        Статистика агентов · попыток {total.attempts} · вход {total.input_tokens.toLocaleString("ru-RU")} · выход {total.output_tokens.toLocaleString("ru-RU")} · {total.estimated_usd === null ? "стоимость неизвестна" : "оценка " + price(total.estimated_usd)}
      </summary>
      <p>
        Раунды ревью плана {plan_rounds} · кода {code_rounds}
        {diff && <> · Файлов {diff.files} · +{diff.additions} −{diff.deletions}
          {diff.binary_files > 0 && <> · Бинарных {diff.binary_files}</>}
        </>}
      </p>
      <div className="table-wrap">
        <table aria-label="Статистика агентов по ролям">
          <thead><tr>
            <th>Роль</th><th>Попытки</th><th>Сбои</th><th>Вход</th><th>Из кеша</th><th>Выход</th>
            <th>Оценка</th><th>Подтверждено</th><th>Уникальных</th><th>Мелкие</th><th>Отклонено</th>
          </tr></thead>
          <tbody>
            {[...Object.entries(roles), ["Итого", total] as const].map(([role, row]) => (
              <tr key={role}>
                <th scope="row">{label(role)}</th>
                <td>{row.attempts}</td><td>{row.failed}</td><td>{row.input_tokens}</td>
                <td>{row.cached_input_tokens}</td><td>{row.output_tokens}</td><td>{price(row.estimated_usd)}</td>
                <td>{row.confirmed}</td><td>{row.unique_confirmed}</td><td>{row.minor}</td><td>{row.disproved}</td>
              </tr>
            ))}
          </tbody>
        </table>
      </div>
      <p className="muted">Вход включает кеш. Оценка рассчитывается по тарифам профиля. Уникальность подтверждённых замечаний определяется по месту, заголовку и сценарию.</p>
      {total.unknown_usage_attempts > 0 && <p className="muted">Показаны только известные токены. Попыток с неполными данными — {total.unknown_usage_attempts}.</p>}
    </details>
  );
}
