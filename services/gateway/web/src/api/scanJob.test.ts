import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { act, createElement, type ReactNode } from 'react';
import { createRoot, type Root } from 'react-dom/client';
import { renderToStaticMarkup } from 'react-dom/server';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import type { Show } from '@/api/types';
import { ScanButton } from '@/components/series/ScanButton';
import { SeriesPosterCard } from '@/components/series/SeriesPosterCard';
import { readScanRecord, type ScanRecord, writeScanRecord } from '@/lib/scanState';
import { useSession } from '@/state/session';

import * as scanJob from './scanJob';

const REF = 'tvdb:12345';
const BUSY = {
  kind: 'busy',
  message: 'series Show busy: stage job 01RUNNING already running',
  data: { existing: { jobId: '01RUNNING' } },
};
const ACCEPTED = { jobId: '01MINE', submittedAt: '2026-01-01T00:00:00Z' };
const FAILED = { state: 'failed', error: { kind: 'internal', message: 'disk gone' } };
const STORED_ERROR: ScanRecord = {
  state: 'error',
  jobId: 'earlier',
  error: { kind: 'internal', message: 'older failure' },
  progressFrozen: 0.5,
  finishedAt: '2026-01-01T00:00:00Z',
};
const OTHER_TAB: ScanRecord = {
  state: 'running',
  jobId: '01OTHER',
  startedAt: '2026-01-01T00:00:00Z',
};

/** The few DOM members React touches to mount; the suite has no DOM. */
class FakeNode extends EventTarget {
  nodeType = 1;
  tagName = 'DIV';
  namespaceURI = 'http://www.w3.org/1999/xhtml';
  ownerDocument: unknown = fakeDocument;
  style = { setProperty() {} };
  setAttribute() {}
  removeAttribute() {}
  appendChild() {}
  insertBefore() {}
  removeChild() {}
}
const fakeDocument = Object.assign(new EventTarget(), {
  nodeType: 9,
  createElement: () => new FakeNode(),
  createElementNS: () => new FakeNode(),
  createTextNode: () => new FakeNode(),
});

type Answer = (status: number, body: unknown) => Promise<void>;

let root: Root | undefined;
let phases: string[];
let scan: scanJob.ScanJobState;
let scanAnswers: Answer[];
let jobAnswers: Answer[];

beforeEach(() => {
  const storage = new Map<string, string>();
  vi.stubGlobal(
    'window',
    Object.assign(new EventTarget(), {
      HTMLIFrameElement: class {},
      localStorage: {
        getItem: (k: string) => storage.get(k) ?? null,
        setItem: (k: string, v: string) => storage.set(k, v),
        removeItem: (k: string) => storage.delete(k),
      },
    }),
  );
  vi.stubGlobal('document', fakeDocument);
  vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true);
  useSession.getState().setMode('ready');

  // Every request waits until the test answers it, so the test owns the order.
  scanAnswers = [];
  jobAnswers = [];
  vi.stubGlobal(
    'fetch',
    (path: string) =>
      new Promise<Response>((resolve) => {
        const answers = path.endsWith('/scan') ? scanAnswers : jobAnswers;
        answers.push((status, body) =>
          act(async () => {
            resolve(Response.json(body, { status }));
            // Let the body and the code awaiting it settle.
            await new Promise((done) => setTimeout(done));
          }),
        );
      }),
  );

  phases = [];
  const real = scanJob.useScanJob;
  vi.spyOn(scanJob, 'useScanJob').mockImplementation((ref) => {
    scan = real(ref);
    phases.push(scan.phase);
    return scan;
  });
});

afterEach(async () => {
  await unmount();
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
});

function Probe() {
  scanJob.useScanJob(REF);
  return null;
}

async function render(node: ReactNode = createElement(Probe)) {
  root ??= createRoot(new FakeNode() as unknown as Element);
  const client = new QueryClient();
  await act(async () => root?.render(createElement(QueryClientProvider, { client }, node)));
}

async function unmount() {
  const mounted = root;
  root = undefined;
  await act(async () => mounted?.unmount());
}

async function answer(answers: Answer[], index: number, status: number, body: unknown) {
  const respond = answers[index];
  if (!respond) {
    throw new Error(`request ${index} was never sent`);
  }
  await respond(status, body);
}

async function click() {
  await act(async () => scan.kickoff());
}

/** What the browser does here when another tab writes the record. */
async function otherTabWrites(record: ScanRecord) {
  writeScanRecord(REF, record);
  const event = Object.assign(new Event('storage'), {
    key: `kura.scan.${REF}`,
    newValue: JSON.stringify(record),
  });
  await act(async () => window.dispatchEvent(event));
}

describe('useScanJob kickoff', () => {
  it('stores an error when the scan could not be submitted', async () => {
    await render();
    await click();
    await answer(scanAnswers, 0, 500, { kind: 'internal', message: 'boom' });
    expect(scan).toMatchObject({ phase: 'error', error: { message: 'boom' } });
    expect(readScanRecord(REF)).toMatchObject({ state: 'error', error: { message: 'boom' } });
  });

  it('stores an error for a 409 that is not busy', async () => {
    await render();
    await click();
    await answer(scanAnswers, 0, 409, { kind: 'conflict', message: 'changed on disk' });
    expect(scan.phase).toBe('error');
    expect(readScanRecord(REF)).toMatchObject({ state: 'error' });
  });

  it('shows busy and stores nothing when another job is running', async () => {
    await render();
    await click();
    await answer(scanAnswers, 0, 409, BUSY);
    expect(scan.phase).toBe('busy');
    expect(readScanRecord(REF)).toBeUndefined();
  });

  it('shows the stored outcome again after a reload', async () => {
    writeScanRecord(REF, STORED_ERROR);
    await render();
    await click();
    await answer(scanAnswers, 0, 409, BUSY);
    expect(scan.phase).toBe('busy');
    expect(readScanRecord(REF)).toEqual(STORED_ERROR);

    await unmount();
    await render();
    expect(scan).toMatchObject({ phase: 'error', error: { message: 'older failure' } });
  });

  it('keeps what it shows until the server has answered', async () => {
    writeScanRecord(REF, STORED_ERROR);
    await render();
    await click();
    expect(scan).toMatchObject({
      phase: 'error',
      error: { message: 'older failure' },
      progressFrozen: 0.5,
    });
    await answer(scanAnswers, 0, 409, BUSY);

    phases = [];
    await click();
    await answer(scanAnswers, 1, 409, BUSY);
    expect(new Set(phases)).toEqual(new Set(['busy']));
  });

  it('shows the scan that starts after a busy answer, and its failure', async () => {
    await render();
    await click();
    await click();
    await answer(scanAnswers, 0, 409, BUSY);
    await answer(scanAnswers, 1, 202, ACCEPTED);
    expect(scan).toMatchObject({ phase: 'running', jobId: '01MINE' });
    await answer(jobAnswers, 0, 200, FAILED);
    expect(scan).toMatchObject({ phase: 'error', error: { message: 'disk gone' } });
  });

  it('keeps a running scan when a second click is answered busy', async () => {
    await render();
    await click();
    await click();
    await answer(scanAnswers, 0, 202, ACCEPTED);
    await answer(scanAnswers, 1, 409, BUSY);
    expect(scan).toMatchObject({ phase: 'running', jobId: '01MINE' });
  });

  it("keeps another tab's scan over a late busy answer, and shows its failure", async () => {
    await render();
    await click();
    await otherTabWrites(OTHER_TAB);
    await answer(scanAnswers, 0, 409, BUSY);
    expect(scan).toMatchObject({ phase: 'running', jobId: '01OTHER' });
    await answer(jobAnswers, 0, 200, FAILED);
    expect(scan).toMatchObject({ phase: 'error', error: { message: 'disk gone' } });
  });

  it.each([
    ['another tab starts', () => otherTabWrites(OTHER_TAB)],
    [
      'this tab starts',
      async () => {
        await click();
        await answer(scanAnswers, 2, 202, { ...ACCEPTED, jobId: '01OTHER' });
      },
    ],
  ])('does not give the progress of a failed scan to the one %s next', async (_, startNext) => {
    await render();
    await click();
    await answer(scanAnswers, 0, 202, ACCEPTED);
    await answer(jobAnswers, 0, 200, { ...FAILED, progress: { current: 3, total: 8 } });
    expect(scan).toMatchObject({ phase: 'error', progressFrozen: 0.375 });
    await click();
    await answer(scanAnswers, 1, 409, BUSY);

    await startNext();
    await answer(jobAnswers, 1, 200, FAILED);
    expect(scan).toMatchObject({ phase: 'error', jobId: '01OTHER', progressFrozen: 0 });
    expect(readScanRecord(REF)).toMatchObject({ jobId: '01OTHER', progressFrozen: 0 });
  });

  it('replaces busy with what another tab reports', async () => {
    await render();
    await click();
    await answer(scanAnswers, 0, 409, BUSY);
    await otherTabWrites(OTHER_TAB);
    expect(scan).toMatchObject({ phase: 'running', jobId: '01OTHER' });
  });
});

describe('SeriesPosterCard', () => {
  const card = (ref: string) =>
    createElement(SeriesPosterCard, {
      show: { ref, directory: ref, status: [] } as unknown as Show,
    });

  it('does not carry busy to another series', async () => {
    await render(card(REF));
    await click();
    await answer(scanAnswers, 0, 409, BUSY);
    expect(scan.phase).toBe('busy');
    await render(card('tvdb:2'));
    expect(scan.phase).toBe('idle');
  });

  it('shows the stored outcome of the series it switches to', async () => {
    writeScanRecord(REF, STORED_ERROR);
    await render(card(REF));
    expect(scan.phase).toBe('error');
    await render(card('tvdb:2'));
    expect(scan.phase).toBe('idle');
    await render(card(REF));
    expect(scan.phase).toBe('error');
  });
});

describe('ScanButton', () => {
  it('says that the scan was not started because another job was running', () => {
    vi.mocked(scanJob.useScanJob).mockReturnValue({
      phase: 'busy',
      progressFrozen: 0,
      kickoff: () => {},
      dismiss: () => {},
    });
    const html = renderToStaticMarkup(
      createElement(ScanButton, { metadataRef: REF, onShowDetails: () => {} }),
    );
    expect(html).toContain('Scan not started: another job was running');
    expect(html).toContain('Scan now');
    expect(html).not.toContain('Scan failed');
    expect(html).not.toContain('disabled');
  });
});
