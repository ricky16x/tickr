"use client";
import Link from "next/link";
import { usePathname, useRouter } from "next/navigation";
import { useEffect, useRef, useState, type ReactNode } from "react";
import type { Instrument } from "@/types";
import { api } from "@/lib/api";
import { authStore, clearSession, hydrateAuth, useAuth } from "@/lib/auth";
import { useFetch, useHotkey, usePrivateFeeds, useSocketStats } from "@/lib/hooks";
import { useInstruments } from "@/lib/instruments";
import {
  type ManagedSocket,
  marketSocket,
  ordersSocket,
  portfolioSocket,
  resetPrivateEvents,
  stopPrivateFeeds,
  subscribeMarket,
} from "@/lib/ws";

const NAV: ReadonlyArray<readonly [string, string]> = [
  ["/overview", "Overview"],
  ["/markets", "Markets"],
  ["/trading", "Trading"],
  ["/portfolio", "Portfolio"],
  ["/orders", "Orders"],
  ["/watchlists", "Watchlists"],
  ["/strategy-lab", "Strategy Lab"],
  ["/admin", "Admin"],
  ["/observatory", "Observatory"],
];

function WsDot({ socket, label }: { socket: ManagedSocket; label: string }) {
  const s = useSocketStats(socket);
  const cls = s.state === "open" ? "bg-up" : s.state === "idle" || s.state === "closed" ? "bg-fg-faint" : "bg-warn";
  return (
    <span className="flex items-center gap-1 text-fg-faint" title={`${label}: ${s.state}`}>
      <span className={`inline-block h-1.5 w-1.5 ${cls}`} aria-hidden="true" />
      {label}
    </span>
  );
}

function SessionStrip() {
  const { data } = useFetch((s) => api.sessions(s), [], { refreshMs: 5000 });
  const sessions = data?.sessions ?? [];
  const clock = sessions[0]?.logical_time;
  return (
    <div className="flex items-center gap-3 whitespace-nowrap text-fg-dim">
      {sessions.map((s) => (
        <span key={s.exchange_id} className="flex items-center gap-1">
          {s.exchange_id}
          <span className={`badge ${s.state === "OPEN" ? "ok" : s.state === "CLOSED" ? "bad" : "warn"}`}>{s.state}</span>
        </span>
      ))}
      {clock && (
        <span className="num" title="Simulation clock (logical time, UTC)">
          SIM {new Date(clock).toISOString().slice(0, 19).replace("T", " ")}Z
        </span>
      )}
    </div>
  );
}

function CommandBar({ open, onClose }: { open: boolean; onClose: () => void }) {
  const router = useRouter();
  const { list } = useInstruments();
  const [q, setQ] = useState("");
  const [idx, setIdx] = useState(0);
  const input = useRef<HTMLInputElement | null>(null);
  useEffect(() => {
    if (open) {
      setQ("");
      setIdx(0);
      setTimeout(() => input.current?.focus(), 0);
    }
  }, [open]);
  if (!open) return null;
  const needle = q.trim().toUpperCase();
  const hits = list
    .filter((i) => !needle || i.symbol.includes(needle) || i.name?.toUpperCase().includes(needle))
    .slice(0, 12);
  const go = (i: Instrument) => {
    router.push(`/trading?symbol=${encodeURIComponent(i.symbol)}&exchange=${encodeURIComponent(i.exchange_id)}`);
    onClose();
  };
  return (
    <div className="fixed inset-0 z-50 bg-black/60" onMouseDown={onClose}>
      <div
        role="dialog"
        aria-label="Symbol search"
        className="mx-auto mt-16 w-[min(520px,94vw)] border border-line bg-surface"
        onMouseDown={(e) => e.stopPropagation()}
      >
        <input
          ref={input}
          className="field !h-8 !border-0 border-b !border-line text-[13px]"
          placeholder="Jump to symbol…  (Enter to open, Esc to close)"
          value={q}
          aria-label="Search symbols"
          onChange={(e) => {
            setQ(e.target.value);
            setIdx(0);
          }}
          onKeyDown={(e) => {
            if (e.key === "Escape") onClose();
            else if (e.key === "ArrowDown") {
              e.preventDefault();
              setIdx((i) => Math.min(i + 1, Math.max(hits.length - 1, 0)));
            } else if (e.key === "ArrowUp") {
              e.preventDefault();
              setIdx((i) => Math.max(i - 1, 0));
            } else if (e.key === "Enter" && hits[idx]) {
              go(hits[idx]);
            }
          }}
        />
        <ul role="listbox" className="max-h-80 overflow-auto">
          {hits.map((i, n) => (
            <li
              key={i.id}
              role="option"
              aria-selected={n === idx}
              className={`flex cursor-pointer items-center gap-3 px-2 h-7 ${n === idx ? "bg-raised" : ""}`}
              onMouseEnter={() => setIdx(n)}
              onClick={() => go(i)}
            >
              <span className="w-24 font-mono">{i.symbol}</span>
              <span className="flex-1 truncate text-fg-dim">{i.name}</span>
              <span className="text-fg-faint">{i.exchange_id}</span>
            </li>
          ))}
          {!hits.length && <li className="px-2 py-2 text-fg-faint">No matching symbols</li>}
        </ul>
      </div>
    </div>
  );
}

export default function AppShell({ children }: { children: ReactNode }) {
  const pathname = usePathname();
  const router = useRouter();
  const { accessToken, user } = useAuth();
  const [cmd, setCmd] = useState(false);
  const [navOpen, setNavOpen] = useState(false);

  useEffect(() => {
    hydrateAuth();
  }, []);
  usePrivateFeeds();
  useEffect(() => {
    const off = subscribeMarket("status", "*");
    return off;
  }, []);
  useEffect(() => setNavOpen(false), [pathname]);

  useHotkey("/", (e) => {
    e.preventDefault();
    setCmd(true);
  });
  useHotkey("Escape", () => setCmd(false), { allowInInput: true });

  async function signOut() {
    const rt = authStore.get().refreshToken;
    try {
      if (rt) await api.logout(rt);
    } catch {}
    clearSession();
    stopPrivateFeeds();
    resetPrivateEvents();
    router.push("/login");
  }

  if (pathname === "/login") return <>{children}</>;

  return (
    <div className="flex h-dvh flex-col">
      <header className="flex h-9 flex-none items-center gap-3 border-b border-line bg-surface px-2">
        <Link href="/overview" className="font-semibold tracking-[0.18em] text-fg">
          TICKR
        </Link>
        <button type="button" className="btn md:hidden" aria-expanded={navOpen} aria-label="Toggle navigation" onClick={() => setNavOpen((o) => !o)}>
          Menu
        </button>
        <nav aria-label="Workspaces" className="hidden items-center md:flex">
          {NAV.map(([href, label]) => {
            const active = pathname === href || pathname.startsWith(href + "/");
            return (
              <Link
                key={href}
                href={href}
                aria-current={active ? "page" : undefined}
                className={`px-2 h-9 flex items-center whitespace-nowrap border-b-2 transition-colors duration-75 ${
                  active ? "border-accent text-fg" : "border-transparent text-fg-dim hover:text-fg"
                }`}
              >
                {label}
              </Link>
            );
          })}
        </nav>
        <button type="button" className="btn ml-2 hidden w-44 justify-between text-fg-faint lg:inline-flex" onClick={() => setCmd(true)}>
          <span>Symbol search</span>
          <kbd className="font-mono">/</kbd>
        </button>
        <div className="ml-auto hidden items-center gap-3 xl:flex">
          <SessionStrip />
          <WsDot socket={marketSocket} label="MKT" />
          <WsDot socket={ordersSocket} label="ORD" />
          <WsDot socket={portfolioSocket} label="PF" />
        </div>
        <div className="ml-auto flex items-center gap-2 xl:ml-3">
          {accessToken ? (
            <>
              <span className="hidden max-w-[10rem] truncate text-fg-dim lg:inline">{user?.display_name || user?.email}</span>
              <button type="button" className="btn whitespace-nowrap" onClick={signOut}>
                Sign out
              </button>
            </>
          ) : (
            <Link className="btn btn-primary" href="/login">
              Sign in
            </Link>
          )}
        </div>
      </header>
      {navOpen && (
        <nav aria-label="Workspaces (mobile)" className="flex flex-col border-b border-line bg-surface md:hidden">
          {NAV.map(([href, label]) => (
            <Link key={href} href={href} className="px-3 h-8 flex items-center border-b border-line text-fg-dim">
              {label}
            </Link>
          ))}
        </nav>
      )}
      <main className="min-h-0 flex-1 overflow-auto">{children}</main>
      <CommandBar open={cmd} onClose={() => setCmd(false)} />
    </div>
  );
}
