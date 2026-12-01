import "./globals.css";
import AppShell from "@/components/AppShell";

export const metadata = {
  title: "TICKR — Trading Workstation",
  description: "Simulated markets, paper trading and strategy research.",
};

export default function RootLayout({ children }) {
  return (
    <html lang="en">
      <body>
        <AppShell>{children}</AppShell>
      </body>
    </html>
  );
}
