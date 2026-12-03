"use client";

/** Last-resort boundary (replaces the root layout), so it carries its own minimal styling. */
export default function GlobalError({ error }) {
  return (
    <html lang="en">
      <body style={{ margin: 0, background: "#090b0e", color: "#d7dee8", font: "12px system-ui, sans-serif" }}>
        <div role="alert" style={{ maxWidth: 520, margin: "10vh auto", padding: 24 }}>
          <h1 style={{ fontSize: 13, color: "#e5534b", margin: 0 }}>TICKR could not start</h1>
          <p style={{ color: "#8591a3" }}>
            {error?.message ? `Error: ${error.message}. ` : ""}This usually means the app was updated while this tab was open.
          </p>
          <button
            onClick={() => window.location.reload()}
            style={{ height: 24, padding: "0 10px", background: "#1d3358", color: "#b9d0fb", border: "1px solid #2e4f8a", cursor: "pointer" }}
          >
            Reload
          </button>
        </div>
      </body>
    </html>
  );
}
