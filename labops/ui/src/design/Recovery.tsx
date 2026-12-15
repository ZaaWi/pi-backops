import { useEffect } from 'preact/hooks';
import { recovery, pendingRecovery } from '../api';
import { Button, SlideDrawer } from './Primitives';

// Keep the one-time download above the router so browser navigation cannot lose it.
export function Recovery() {
  const bundle = recovery.value,
    busy = pendingRecovery.value;
  function recover(value: string) {
    recovery.value = value;
  }
  useEffect(() => {
    if (!busy && !bundle) return;
    function guard(e: BeforeUnloadEvent) {
      e.preventDefault();
      e.returnValue = true;
    }
    addEventListener('beforeunload', guard);
    return () => removeEventListener('beforeunload', guard);
  }, [busy, bundle]);
  function download() {
    const a = document.createElement('a');
    a.href = URL.createObjectURL(new Blob([bundle], { type: 'text/plain' }));
    a.download = 'labops-recovery.txt';
    a.click();
    setTimeout(() => URL.revokeObjectURL(a.href), 30000);
    recover('');
  }
  return bundle ? (
    <SlideDrawer
      title="Save recovery credentials"
      modal
      close={() => {
        if (confirm('Discard the only copy of the recovery bundle?')) recover('');
      }}
    >
      <p>This download is available once. Store it securely offline.</p>
      <Button class="primary" onClick={download}>
        Download Recovery Bundle
      </Button>
    </SlideDrawer>
  ) : null;
}
