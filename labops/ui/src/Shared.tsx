import { useEffect, useState } from 'preact/hooks';
import type { JSX } from 'preact';

export interface StatusTone {
  key: string;
  label: string;
  tone: 'ok' | 'warn' | 'bad' | 'neutral';
}

export function StatusChip({ tone, children }: { tone: StatusTone['tone']; children: preact.ComponentChildren }) {
  return <span className={`status-chip ${tone}`}>{children}</span>;
}

export function EmptyState({ text, icon = '⌁' }: { text: string; icon?: string }) {
  return (
    <div className="empty">
      <span className="empty-icon" aria-hidden="true">{icon}</span>
      {text}
    </div>
  );
}

export function WaitingState({ text = 'Loading…' }: { text?: string }) {
  return <div className="waiting">{text}</div>;
}

export function Skeleton({ width = '100%', height = 14 }: { width?: string | number; height?: number }) {
  return <div className="skeleton" style={{ width, height }} />;
}

export function Code({ children }: { children: preact.ComponentChildren }) {
  return <code>{children}</code>;
}

export function PrimaryCell({ name, detail }: { name: string; detail?: string }) {
  return (
    <div className="stack">
      <span className="primary-cell">{name}</span>
      {detail && <span className="secondary-cell">{detail}</span>}
    </div>
  );
}

export function Truncated({ value }: { value: string }) {
  return (
    <span className="truncate" title={value}>{value}</span>
  );
}

export function Chip({ status }: { status: StatusTone }) {
  return <StatusChip tone={status.tone}>{status.label}</StatusChip>;
}

export type FieldChange = <T,>(k: string) => (e: JSX.TargetedEvent<HTMLInputElement | HTMLSelectElement, Event>) => void;

export interface TableColumn<T> {
  label: string;
  render: (row: T) => preact.ComponentChildren;
  align?: 'left' | 'right';
}

const PAGE_SIZES = [10, 25, 50] as const;

export function PaginationBar({ total, page, perPage, totalPages, onPage, onPerPage }: {
  total: number;
  page: number;
  perPage: number;
  totalPages: number;
  onPage: (p: number) => void;
  onPerPage: (n: number) => void;
}) {
  return (
    <div className="pagination">
      <span className="pagination-count">{total} shown</span>
      <div className="pagination-controls">
        <button className="btn btn-sm" type="button" disabled={page <= 1} onClick={() => onPage(page - 1)}>‹ Prev</button>
        <span className="pagination-status">Page {page} of {totalPages}</span>
        <button className="btn btn-sm" type="button" disabled={page >= totalPages} onClick={() => onPage(page + 1)}>Next ›</button>
        <label className="pagination-per">
          <span className="sr-only">Rows per page</span>
          <select aria-label="Rows per page" value={perPage} onChange={e => onPerPage(Number((e.target as HTMLSelectElement).value))}>
            {PAGE_SIZES.map(n => <option key={n} value={n}>{n}/page</option>)}
          </select>
        </label>
      </div>
    </div>
  );
}

export function DataTable<T>({ columns, rows, emptyLabel, pageSize = 10 }: {
  columns: TableColumn<T>[];
  rows: T[];
  emptyLabel: string;
  pageSize?: number;
}) {
  const [page, setPage] = useState(1);
  const [perPage, setPerPage] = useState(pageSize);
  const totalPages = Math.max(1, Math.ceil(rows.length / perPage));
  const safePage = Math.min(page, totalPages);
  useEffect(() => {
    if (page > totalPages) setPage(totalPages);
  }, [totalPages, page]);

  if (!rows.length) return <EmptyState text={emptyLabel} />;
  const start = (safePage - 1) * perPage;
  const slice = rows.slice(start, start + perPage);
  return (
    <>
      <table>
        <thead>
          <tr>{columns.map(col => <th key={col.label} scope="col">{col.label}</th>)}</tr>
        </thead>
        <tbody>
          {slice.map((row, i) => (
            <tr key={start + i}>{columns.map(col => <td key={col.label}>{col.render(row)}</td>)}</tr>
          ))}
        </tbody>
      </table>
      {rows.length > perPage && (
        <PaginationBar total={rows.length} page={safePage} perPage={perPage} totalPages={totalPages} onPage={setPage} onPerPage={setPerPage} />
      )}
    </>
  );
}