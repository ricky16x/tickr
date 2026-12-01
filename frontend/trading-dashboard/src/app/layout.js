import "./globals.css";

export const metadata = {
  title: "TICKR — Market Simulation & Paper Trading",
  description: "Every Tick. Every Trade. Every System.",
};

/**
 * Root layout for the TICKR Next.js application.
 * @param {{ children: import("react").ReactNode }} props
 */
export default function RootLayout({ children }) {
  return (
    <html lang="en">
      <body className="min-h-screen antialiased">{children}</body>
    </html>
  );
}
