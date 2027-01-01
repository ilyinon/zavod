import { useEffect, useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { api, type ArtifactPage } from "./api";

export function ArtifactView({ id, view }: { id: string; view?: "check_output" }) {
  const [cursor, setCursor] = useState("0");
  const query = useQuery({
    queryKey: ["artifact", id, cursor, view],
    queryFn: () => api<ArtifactPage>(`/artifacts/${id}?cursor=${cursor}${view ? `&view=${view}` : ""}`),
  });
  useEffect(() => {
    setCursor("0");
  }, [id, view]);
  return (
    <>
      {query.error && <p role="alert" className="error">{query.error.message}</p>}
      <pre className="document">{query.data ? (view && !query.data.content ? "Вывод пуст." : query.data.content) : "Загрузка…"}</pre>
      {query.data?.next_cursor && (
        <button onClick={() => setCursor(query.data!.next_cursor)}>
          Следующая часть
        </button>
      )}
      <p className="muted small">
        {query.data
          ? `${query.data.size} байт${view ? "" : ` · ${query.data.artifact.sha256.slice(0, 12)}`}`
          : ""}
      </p>
    </>
  );
}
