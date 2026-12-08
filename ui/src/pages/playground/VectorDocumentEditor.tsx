import { useId, useLayoutEffect, useRef } from "react";
import { useTranslation } from "react-i18next";
import { Button } from "../../components/ui/button";
import { Textarea } from "../../components/ui/textarea";
import type { VectorDocument } from "./vectorExperiments";

export default function VectorDocumentEditor({ title, documents, onAdd, onEdit, onRemove }: {
  title: string;
  documents: VectorDocument[];
  onAdd: (document: VectorDocument) => void;
  onEdit: (document: VectorDocument) => void;
  onRemove: (id: number) => void;
}) {
  const { t } = useTranslation("playground");
  const prefix = useId();
  const list = useRef<HTMLDivElement>(null);
  const add = useRef<HTMLButtonElement>(null);
  const focus = useRef<number | null>(null);
  useLayoutEffect(() => {
    if (focus.current === null) return;
    const next = list.current?.querySelectorAll("textarea")[focus.current] ?? add.current;
    next?.focus();
    focus.current = null;
  }, [documents]);

  return <div className="playground-vector-docs">
    <div className="playground-vector-line">
      <h5>{title}</h5>
      <Button type="button" size="sm" variant="secondary" ref={add} onClick={() => {
        const id = (documents[documents.length - 1]?.id ?? 0) + 1;
        focus.current = documents.length;
        onAdd({ id, text: "" });
      }}>{t("vector.add")}</Button>
    </div>
    <div className="playground-vector-list" ref={list}>
      {documents.map((doc, index) => {
        const label = t("vector.document", { number: index + 1 });
        const fieldID = prefix + "-" + doc.id;
        return <div key={doc.id}>
          <div className="playground-vector-line">
            <label htmlFor={fieldID}>{label}</label>
            <Button type="button" size="sm" variant="ghost" aria-label={t("vector.removeNumber", { number: index + 1 })}
              onClick={() => {
                focus.current = Math.max(0, Math.min(index, documents.length - 2));
                onRemove(doc.id);
              }}>{t("vector.remove")}</Button>
          </div>
          <Textarea id={fieldID} rows={2} value={doc.text} onChange={event =>
            onEdit({ id: doc.id, text: event.target.value })} />
        </div>;
      })}
    </div>
  </div>;
}
