"use client";
import Link from "next/link";
import { usePathname, useRouter } from "next/navigation";
import { useEffect, useRef, useState, type ReactNode } from "react";
import type { Instrument } from "@/types";
import { api } from "@/lib/api";
import { authStore, clearSession, hydrateAuth, useAuth } from "@/lib/auth";
import { useFetch, useHotkey, usePrivateFeeds, useSocketStats } from "@/lib/hooks";
import { MarketClocks } from "@/components/ui";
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
    <span className="flex items-center gap-1.5 whitespace-nowrap text-fg-dim" title={`${label}: ${s.state}`}>
      <span className={`inline-block h-1.5 w-1.5 rounded-full ${cls}`} aria-hidden="true" />
      {label}
    </span>
  );
}

function SessionStrip() {
  const { data } = useFetch((s) => api.sessions(s), [], { refreshMs: 1000 });
  const sessions = data?.sessions ?? [];
  const clock = sessions[0]?.logical_time;
  return (
    <div className="flex items-center gap-4 whitespace-nowrap text-fg-dim">
      {sessions.map((s) => (
        <span key={s.exchange_id} className="flex items-center gap-1.5">
          {s.exchange_id}
          <span className={`badge ${s.state === "OPEN" ? "ok" : s.state === "CLOSED" ? "bad" : "warn"}`}>{s.state}</span>
        </span>
      ))}
      <MarketClocks logicalTime={clock} compact />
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
    <div className="fixed inset-0 z-50 bg-black/60 px-4 backdrop-blur-sm" onMouseDown={onClose}>
      <div
        role="dialog"
        aria-label="Symbol search"
        className="pane mx-auto mt-24 max-w-lg animate-enter shadow-2xl motion-reduce:animate-none"
        onMouseDown={(e) => e.stopPropagation()}
      >
        <input
          ref={input}
          className="h-11 w-full border-b border-line bg-transparent px-4 outline-none placeholder:text-fg-faint"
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
        <ul role="listbox" className="max-h-80 overflow-auto p-1">
          {hits.map((i, n) => (
            <li
              key={i.id}
              role="option"
              aria-selected={n === idx}
              className={`flex h-9 cursor-pointer items-center gap-3 rounded-md px-3 ${n === idx ? "bg-raised" : ""}`}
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
      <header className="flex h-12 flex-none items-center gap-4 border-b border-line px-4">
        <Link href="/overview" className="text-[15px] font-semibold">
          TICKR
        </Link>
        <button type="button" className="btn lg:hidden" aria-expanded={navOpen} aria-label="Toggle navigation" onClick={() => setNavOpen((o) => !o)}>
          Menu
        </button>
        <nav aria-label="Workspaces" className="hidden items-center gap-1 lg:flex">
          {NAV.map(([href, label]) => {
            const active = pathname === href || pathname.startsWith(href + "/");
            return (
              <Link
                key={href}
                href={href}
                aria-current={active ? "page" : undefined}
                className={`flex h-8 items-center whitespace-nowrap rounded-md px-2.5 transition-colors ${
                  active ? "bg-raised font-medium text-fg" : "text-fg-dim hover:text-fg"
                }`}
              >
                {label}
              </Link>
            );
          })}
        </nav>
        <div className="ml-auto flex items-center gap-3">
          <button type="button" className="btn hidden w-40 justify-between text-fg-faint xl:inline-flex" onClick={() => setCmd(true)}>
            <span>Search symbols</span>
            <kbd className="font-mono">/</kbd>
          </button>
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
        <nav aria-label="Workspaces (mobile)" className="flex flex-col border-b border-line bg-surface p-2 lg:hidden">
          {NAV.map(([href, label]) => (
            <Link key={href} href={href} className="flex h-9 items-center rounded-md px-3 text-fg-dim hover:bg-raised hover:text-fg">
              {label}
            </Link>
          ))}
        </nav>
      )}
      <main className="min-h-0 flex-1 overflow-auto">{children}</main>
      <footer className="flex h-8 flex-none items-center gap-4 overflow-x-auto border-t border-line px-4 text-xs">
        <SessionStrip />
        <div className="ml-auto flex items-center gap-4">
          <WsDot socket={marketSocket} label="Market" />
          <WsDot socket={ordersSocket} label="Orders" />
          <WsDot socket={portfolioSocket} label="Portfolio" />
        </div>
      </footer>
      <CommandBar open={cmd} onClose={() => setCmd(false)} />
    </div>
  );
}
