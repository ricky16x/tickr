export default function HomePage() {
  return (
    <main className="mx-auto flex min-h-screen max-w-4xl flex-col justify-center px-6 py-16">
      <div className="border border-[var(--border-subtle)] bg-[var(--bg-surface)] p-8">
        <p className="text-xs uppercase tracking-[0.2em] text-[var(--text-secondary)]">
          TICKR Platform — Phase 1A Foundation
        </p>
        <h1 className="mt-3 text-2xl font-semibold tracking-tight">
          Every Tick. Every Trade. Every System.
        </h1>
        <p className="mt-3 text-sm leading-6 text-[var(--text-secondary)]">
          Workspace initialized with Next.js, React, Strict JavaScript, and Tailwind CSS.
          Design tokens and trading workspaces will be built in subsequent phases.
        </p>
      </div>
    </main>
  );
}
