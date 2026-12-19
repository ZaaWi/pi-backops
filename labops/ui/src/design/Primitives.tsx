import { Fragment, type ComponentChildren as UI, type JSX } from 'preact';
import { useEffect, useRef, useState } from 'preact/hooks';
import { locked, mutate, notify, type Change, type Resource } from '../api';
export type { UI };
export const stamp = (v?: number | string | null, timeZone = 'Africa/Tripoli') =>
  v
    ? new Date(typeof v === 'number' ? v * 1000 : v).toLocaleString('en-GB', {
        timeZone,
        month: 'short',
        day: '2-digit',
        hour: '2-digit',
        minute: '2-digit',
      })
    : '—';
export const num = (v?: number | null) =>
  v == null ? '—' : v.toLocaleString('en', { maximumFractionDigits: 1 });
export function bytes(v?: number | null) {
  if (v == null) return '—';
  const n = Math.min(4, Math.floor(Math.log2(Math.max(Math.abs(v), 1)) / 10));
  return num(v / 1024 ** n) + ' ' + ['B', 'KiB', 'MiB', 'GiB', 'TiB'][n];
}
export const duration = (ms: number) =>
  Math.floor(ms / 3600000) +
  'h ' +
  Math.floor((ms / 60000) % 60) +
  'm ' +
  Math.floor((ms / 1000) % 60) +
  's';
export function Button(p: JSX.ButtonHTMLAttributes<HTMLButtonElement>) {
  return <button {...p} type="button" />;
}
export function Copy({ value, label = 'Copy' }: { value: string; label?: string }) {
  return (
    <Button
      title={value}
      onClick={async () => {
        try {
          await navigator.clipboard.writeText(value);
          notify('Copied to clipboard');
        } catch {
          notify('Unable to access clipboard');
        }
      }}
    >
      {label}
    </Button>
  );
}
export function Load<T>({ from, children }: { from: Resource<T>; children: (data: T) => UI }) {
  return (
    <>
      {from.error && (
        <div role="alert">
          {from.error}
          {from.data ? ' · Showing previous data' : ''}
        </div>
      )}
      {from.data != null
        ? children(from.data)
        : !from.error && <p>{from.data === null ? 'No records' : 'Loading…'}</p>}
    </>
  );
}
export function Card({ title, action, children }: { title?: UI; action?: UI; children: UI }) {
  return (
    <section class="card stack">
      {(title || action) && (
        <div class="row spread">
          <h2>{title}</h2>
          {action}
        </div>
      )}
      {children}
    </section>
  );
}
export function Pill({ children, tone = '' }: { children: UI; tone?: string }) {
  return <span class={'pill ' + tone}>{children}</span>;
}
export function Status({ value }: { value?: string | null }) {
  return (
    <Pill
      tone={
        /^(ready|online|succeeded|healthy|connected|cleared|valid|trusted|ok|active)$/i.test(value || '')
          ? 'good'
          : /failed|timed_out|aborted|interrupted|critical|offline|error|unhealthy|disconnected|unreachable|not ready/i.test(
                value || '',
              )
            ? 'bad'
            : /major|minor|partial|queued|running|unknown/i.test(value || '')
              ? 'warn'
              : ''
      }
    >
      {value?.replaceAll('_', ' ') || 'Unknown'}
    </Pill>
  );
}
export function Bar({ label, value }: { label: string; value?: number | null }) {
  return (
    <div class="meter">
      <div class="row spread">
        <small>{label}</small>
        <code>
          {num(value)}
          {value != null && '%'}
        </code>
      </div>
      <div>
        <i
          style={{
            width: Math.max(0, Math.min(100, value ?? 0)) + '%',
            background: (value ?? 0) > 90 ? 'var(--bad)' : undefined,
          }}
        />
      </div>
    </div>
  );
}
export function StatStrip({ items }: { items: [string, UI, UI][] }) {
  return (
    <div class="stats">
      {items.map(([name, value, detail]) => (
        <div class="card stat" key={name}>
          <small>{name}</small>
          <strong>{value}</strong>
          <small>{detail}</small>
        </div>
      ))}
    </div>
  );
}
export function PageHeader({ title, subtitle }: { title: string; subtitle: string }) {
  return (
    <header>
      <h1>{title}</h1>
      <p>{subtitle}</p>
    </header>
  );
}
export function TabBar({
  tabs,
  active,
  base,
}: {
  tabs: Record<string, string>;
  active: string;
  base: string;
}) {
  const ref = useRef<HTMLElement>(null);
  useEffect(() => {
    const nav = ref.current;
    const link = nav?.querySelector('a[aria-current]');
    if (nav && link) {
      const left = link.getBoundingClientRect().left - nav.getBoundingClientRect().left;
      if (left < 0 || left + link.clientWidth > nav.clientWidth) nav.scrollLeft += left;
    }
  }, [active]);
  return (
    <nav ref={ref} class="tabs">
      {Object.entries(tabs).map(([id, label]) => (
        <a aria-current={id === active ? 'page' : undefined} href={'#/' + base + '/' + id}>
          {label}
        </a>
      ))}
    </nav>
  );
}
export function Filters({
  values,
  selected,
  onSelect,
}: {
  values: string[];
  selected: string;
  onSelect: (s: string) => void;
}) {
  return (
    <div class="row filters">
      {values.map((v) => (
        <Button aria-pressed={v === selected} onClick={() => onSelect(v)}>
          {v}
        </Button>
      ))}
    </div>
  );
}
export function Pager({ page, set, next }: { page: number; set: (p: number) => void; next: boolean }) {
  return page === 1 && !next ? null : (
    <div class="row pager">
      <Button disabled={page <= 1} onClick={() => set(page - 1)}>
        Previous
      </Button>
      Page {page}
      <Button disabled={!next} onClick={() => set(page + 1)}>
        Next
      </Button>
    </div>
  );
}
type Column<T> = [string, (r: T) => UI, ((r: T) => string | number)?];
export function DataTable<T>({
  rows,
  columns,
  details,
  size = 8,
  search = true,
  empty = 'No matching records',
}: {
  rows: T[];
  columns: Column<T>[];
  details?: (r: T) => UI;
  size?: number;
  search?: boolean;
  empty?: string;
}) {
  const [query, filter] = useState(''),
    [sort, order] = useState<[number, number]>([-1, 1]),
    [index, go] = useState(1),
    [open, expand] = useState<T>();
  const items = (rows || []).filter(
    (r) => !query || JSON.stringify(r).toLowerCase().includes(query.toLowerCase()),
  );
  const key = columns[sort[0]]?.[2];
  if (key)
    items.sort((a, b) => {
      const left = key(a),
        right = key(b);
      const comparison =
        typeof left === 'number' && typeof right === 'number'
          ? left - right
          : String(left).localeCompare(String(right), undefined, { numeric: true });
      return sort[1] * comparison;
    });
  const page = Math.min(index, Math.ceil(items.length / size) || 1);
  return (
    <>
      {search && (
        <input
          class="search"
          name="searchInput"
          type="search"
          placeholder="Filter rows…"
          aria-label="Filter rows"
          value={query}
          onInput={(e) => {
            go(1);
            filter(e.currentTarget.value);
          }}
        />
      )}
      <div class="scroll" tabIndex={0}>
        <table>
          <thead>
            <tr>
              {columns.map(([title, , by], i) => (
                <th>
                  {by ? (
                    <Button
                      onClick={() => {
                        order([i, sort[0] === i ? -sort[1] : 1]);
                        go(1);
                      }}
                    >
                      {title} {sort[0] === i ? (sort[1] > 0 ? '↑' : '↓') : '↕'}
                    </Button>
                  ) : (
                    title
                  )}
                </th>
              ))}
              {details && <th>Details</th>}
            </tr>
          </thead>
          <tbody>
            {items.slice((page - 1) * size, page * size).map((r) => (
              <Fragment>
                <tr>
                  {columns.map(([, cell]) => (
                    <td>{cell(r)}</td>
                  ))}
                  {details && (
                    <td>
                      <Button
                        aria-expanded={open === r}
                        onClick={() => expand(open === r ? undefined : r)}
                      >
                        {open === r ? 'Close' : 'Details'}
                      </Button>
                    </td>
                  )}
                </tr>
                {details && open === r && (
                  <tr>
                    <td colSpan={columns.length + 1}>{details(r)}</td>
                  </tr>
                )}
              </Fragment>
            ))}
          </tbody>
        </table>
      </div>
      {!items.length && <p>{empty}</p>}
      <Pager page={page} set={go} next={page * size < items.length} />
    </>
  );
}
export function SlideDrawer({
  title,
  close,
  children,
  modal = false,
  busy = false,
}: {
  title: string;
  close: () => void;
  children: UI;
  modal?: boolean;
  busy?: boolean;
}) {
  const ref = useRef<HTMLDialogElement>(null);
  useEffect(() => {
    const dialog = ref.current!;
    dialog.showModal();
    return () => dialog.close();
  }, []);
  return (
    <dialog
      aria-label={title}
      ref={ref}
      class={modal ? 'modal' : 'drawer'}
      onCancel={(e) => {
        e.preventDefault();
        if (!busy) close();
      }}
    >
      <div class="stack">
        <div class="row spread">
          <h2>{title}</h2>
          <Button aria-label="Close" disabled={busy} onClick={close}>
            ×
          </Button>
        </div>
        {children}
      </div>
    </dialog>
  );
}
export function Field({
  label,
  value,
  set,
  type = 'text',
  options,
  help,
  disabled,
  ...attrs
}: {
  label: string;
  value?: string | number | null;
  set: (s: string) => void;
  type?: string;
  options?: string[];
  help?: string;
  disabled?: boolean;
  min?: number;
  max?: number;
  step?: number | string;
  placeholder?: string;
}) {
  const props = {
    disabled: disabled ?? locked(),
    value: value ?? '',
    onInput: (e: Event) => set((e.currentTarget as HTMLInputElement).value),
  };
  return (
    <label>
      {label}
      {options ? (
        <select {...props}>
          {options.map((x) => (
            <option value={x}>{x}</option>
          ))}
        </select>
      ) : type === 'longtext' ? (
        <textarea rows={5} autoComplete="off" {...props} />
      ) : (
        <input {...props} {...attrs} type={type} autoComplete="off" />
      )}
      {help && <small>{help}</small>}
    </label>
  );
}
export function Toggle({
  label,
  value,
  set,
  disabled,
}: {
  label: string;
  value: boolean;
  set: (v: boolean) => void;
  disabled?: boolean;
}) {
  return (
    <label class="row toggle">
      <input
        role="switch"
        type="checkbox"
        checked={value}
        disabled={disabled || locked()}
        onChange={(e) => set(e.currentTarget.checked)}
      />
      {label}
    </label>
  );
}
type CommitProps = {
  change: Change;
  done: () => void;
  disabled?: boolean;
  danger?: boolean;
  label?: string;
  onBusy?: (b: boolean) => void;
};
export function Commit({
  change,
  done,
  disabled,
  danger,
  label = 'Save Changes',
  onBusy,
  discard,
}: CommitProps & { discard?: () => void }) {
  const [reason, set] = useState(''),
    [error, fail] = useState(''),
    [busy, wait] = useState(false);
  async function save() {
    if (busy) return;
    if (new TextEncoder().encode(reason.trim()).length > 512) {
      fail('Audit reason exceeds 512 bytes.');
      return;
    }
    wait(true);
    onBusy?.(true);
    fail('');
    try {
      await mutate(change, reason);
      done();
    } catch (e) {
      fail(String(e));
    } finally {
      wait(false);
      onBusy?.(false);
    }
  }
  return (
    <div class="commit">
      {error && <div role="alert">{error}</div>}
      <div class="row">
        {discard && (
          <Button disabled={busy} onClick={discard}>
            Discard
          </Button>
        )}
        <input
          aria-label="Audit reason"
          title="A change reason is always required."
          placeholder="Reason (min 4 chars)"
          maxLength={512}
          value={reason}
          onInput={(e) => set(e.currentTarget.value)}
        />
        <Button
          class={danger ? 'danger' : 'primary'}
          disabled={locked() || disabled || busy || [...reason.trim()].length < 4}
          onClick={save}
        >
          {busy ? 'Saving…' : label}
        </Button>
      </div>
    </div>
  );
}
export function MutationBar({ discard, ...props }: Omit<CommitProps, 'done'> & { discard: () => void }) {
  return (
    <div class="mutation">
      <b>Unsaved changes</b>
      <Commit {...props} discard={discard} done={discard} />
    </div>
  );
}
export function ConfirmModal({
  title,
  close,
  children,
  ...props
}: Omit<CommitProps, 'done'> & { title: string; close: () => void; children?: UI }) {
  const [busy, set] = useState(false);
  return (
    <SlideDrawer title={title} close={close} modal busy={busy}>
      {children}
      <Commit {...props} label={props.label || title} done={close} onBusy={set} />
    </SlideDrawer>
  );
}
export function Action({
  label,
  children,
  disabled,
  danger,
  change,
  primary,
  title = label,
}: Omit<CommitProps, 'done' | 'label'> & {
  label: string;
  title?: string;
  children?: UI;
  primary?: boolean;
}) {
  // A polling table may reorder while the dialog is open. Keep the reviewed target fixed.
  const [pending, set] = useState<{ change: Change; title: string; children: UI }>();
  return (
    <>
      <Button
        class={danger ? 'danger' : primary ? 'primary' : ''}
        disabled={locked() || disabled}
        onClick={() => set({ change, title, children })}
      >
        {label}
      </Button>
      {pending && (
        <ConfirmModal
          title={pending.title}
          close={() => set(undefined)}
          change={pending.change}
          danger={danger}
        >
          {pending.children || <p>Confirm this operation and record the reason in the audit log.</p>}
        </ConfirmModal>
      )}
    </>
  );
}
