import { Suspense } from "react";
import TradingTerminal from "@/features/trading/TradingTerminal";

export default function TradingPage() {
  return (
    <Suspense fallback={<div className="p-3 text-fg-faint">Loading terminal…</div>}>
      <TradingTerminal />
    </Suspense>
  );
}
