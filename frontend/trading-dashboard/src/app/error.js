"use client";
import { useEffect } from "react";

const RELOAD_FLAG = "tickr.chunk-reload";

/** True for failures caused by a stale deployment (old HTML pointing at chunks that no longer exist). */
function isChunkError(error) {
  return /ChunkLoadError|Loading chunk|Failed to fetch dynamically imported module/i.test(`${error?.name} ${error?.message}`);
}

/** Route-level error boundary: keeps the top bar, names the failure and offers a way out. */
export default function RouteError({ error, reset }) {
  const stale = isChunkError(error);
  useEffect(() => {
    // A stale chunk usually means the app was redeployed under an open tab: reload once automatically.
    if (stale && !window.sessionStorage.getItem(RELOAD_FLAG)) {
      window.sessionStorage.setItem(RELOAD_FLAG, "1");
      window.location.reload();
    }
  }, [stale]);

  return (
    <div role="alert" className="mx-auto max-w-xl p-6">
      <h1 className="text-[13px] font-semibold text-down">{stale ? "This page is out of date" : "This page failed to render"}</h1>
      <p className="mt-2 text-fg-dim">
        {stale
          ? "TICKR was updated while this tab was open. Reload to load the current version."
          : "The rest of the app is unaffected. Try again, or go to another workspace from the bar above."}
      </p>
      {!stale && error?.message && <pre className="mt-3 overflow-auto border border-line bg-canvas p-2 font-mono text-[11px] text-fg-dim">{error.message}</pre>}
      <div className="mt-4 flex gap-2">
        <button className="btn btn-primary" onClick={() => (stale ? window.location.reload() : reset())}>
          {stale ? "Reload" : "Try again"}
        </button>
        <a className="btn" href="/overview">Go to Overview</a>
      </div>
    </div>
  );
}
