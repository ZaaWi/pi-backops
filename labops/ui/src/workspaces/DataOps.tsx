import { useState } from 'preact/hooks';
import { locked, paths, reload, useResource } from '../api';
import { Action, Card, Field, Load, MutationBar, Pill, Toggle } from '../design/Primitives';

const numericFields = {
  pipeline_interval_seconds: 'Pipeline interval (seconds)',
  query_timeout_seconds: 'Query timeout (seconds)',
  max_history_runs: 'Maximum history runs',
};
const sourceLabels = {
  prometheus: 'Prometheus',
  iot_api: 'IoT API',
  labops: 'LabOps',
  dimora: 'Dimora',
  ai_control: 'AI Control',
};
type NumericField = keyof typeof numericFields;
type SourceName = keyof typeof sourceLabels;
type Source = { enabled: boolean; url: string };
type Settings = {
  pipeline_enabled: boolean;
  run_on_start: boolean;
  sources: Record<SourceName, Source>;
} & Record<NumericField, number>;
type Config = Settings & { version: number; updated_at: string };
type Runtime = {
  configured: boolean;
  status: 'active' | 'paused' | 'unconfigured' | 'unavailable';
  readOnly: boolean;
  config?: Config;
};
type Values = Omit<Settings, NumericField> & Record<NumericField, string>;
const numbers = Object.entries(numericFields) as [NumericField, string][];
const sources = Object.entries(sourceLabels) as [SourceName, string][];
const statuses = {
  active: 'Active',
  paused: 'Paused',
  unconfigured: 'Unconfigured',
  unavailable: 'Unavailable',
};

function valuesOf(config: Config): Values {
  return {
    pipeline_enabled: config.pipeline_enabled,
    run_on_start: config.run_on_start,
    sources: config.sources,
    pipeline_interval_seconds: String(config.pipeline_interval_seconds),
    query_timeout_seconds: String(config.query_timeout_seconds),
    max_history_runs: String(config.max_history_runs),
  };
}

export function DataOps() {
  const resource = useResource<Runtime>(paths.dataops);
  return (
    <Load from={resource}>
      {(runtime) => <DataOpsSettings runtime={runtime} disconnected={Boolean(resource.error)} />}
    </Load>
  );
}

function DataOpsSettings({ runtime, disconnected }: { runtime: Runtime; disconnected: boolean }) {
  const [draft, setDraft] = useState<{ base: Config; values: Values }>();
  const [busy, setBusy] = useState(false);
  const config = runtime.config;
  const base = draft?.base ?? config;
  const original = base && valuesOf(base);
  const values = draft?.values ?? original;
  const isDirty = JSON.stringify(values) !== JSON.stringify(original);
  const conflict = draft && config && draft.base.version !== config.version;
  const disabled = locked() || runtime.readOnly || disconnected || !config || busy;
  function edit(patch: Partial<Values>) {
    if (!base || !values) return;
    const next = { ...values, ...patch };
    setDraft(JSON.stringify(next) === JSON.stringify(original) ? undefined : { base, values: next });
  }
  function discard() {
    setDraft(undefined);
    reload();
  }

  return (
    <>
      <Card
        title="DataOps"
        action={
          <Action
            label="Run Pipeline Now"
            disabled={disabled}
            change={{ path: paths.dataops + '/run' }}
          >
            Queue a DataOps pipeline run using the saved configuration?
          </Action>
        }
      >
        <div class="row">
          <span>Connection</span>
          <Pill tone={config && !disconnected ? 'good' : ''}>
            {disconnected || !config ? (runtime.configured ? 'Unavailable' : 'Unconfigured') : 'Connected'}
          </Pill>
          <span>Scheduler</span>
          <Pill tone={!disconnected && runtime.status === 'active' ? 'good' : ''}>
            {disconnected ? 'Unavailable' : statuses[runtime.status]}
          </Pill>
        </div>
      </Card>
      {base && values && (
        <>
          <Card title="Scheduler Policy">
            <div class="row">
              <Toggle
                label="Enable pipeline scheduler"
                value={values.pipeline_enabled}
                set={(pipeline_enabled) => edit({ pipeline_enabled })}
                disabled={disabled}
              />
              <Toggle
                label="Run on start"
                value={values.run_on_start}
                set={(run_on_start) => edit({ run_on_start })}
                disabled={disabled}
              />
            </div>
            <div class="fields">
              {numbers.map(([key, label]) => (
                <Field
                  key={key}
                  label={label}
                  help={key === 'pipeline_interval_seconds' ? 'Set to 0 to pause periodic runs.' : undefined}
                  type="number"
                  step={1}
                  value={values[key]}
                  set={(value) => edit({ [key]: value })}
                  disabled={disabled}
                />
              ))}
            </div>
          </Card>
          <Card title="Source Connectors">
            <div class="fields">
              {sources.map(([key, label]) => {
                const source = values.sources[key];
                const setSource = (patch: Partial<Source>) =>
                  edit({ sources: { ...values.sources, [key]: { ...source, ...patch } } });
                return (
                  <div class="stack" key={key}>
                    <Toggle
                      label={label}
                      value={source.enabled}
                      set={(enabled) => setSource({ enabled })}
                      disabled={disabled}
                    />
                    <Field
                      label={label + ' URL'}
                      type="url"
                      value={source.url}
                      set={(url) => setSource({ url })}
                      disabled={disabled}
                    />
                  </div>
                );
              })}
            </div>
          </Card>
          {isDirty && (
            <>
              {conflict && (
                <div role="alert">DataOps settings changed. Discard this draft to load the latest settings.</div>
              )}
              <MutationBar
                change={{
                  path: paths.dataops,
                  method: 'PUT',
                  body: {
                    ...values,
                    version: base.version,
                    pipeline_interval_seconds: Number(values.pipeline_interval_seconds),
                    query_timeout_seconds: Number(values.query_timeout_seconds),
                    max_history_runs: Number(values.max_history_runs),
                  },
                }}
                disabled={
                  disabled ||
                  Boolean(conflict) ||
                  numbers.some(([key]) => !values[key].trim() || !Number.isSafeInteger(Number(values[key])))
                }
                onBusy={setBusy}
                discard={discard}
              />
            </>
          )}
        </>
      )}
    </>
  );
}
