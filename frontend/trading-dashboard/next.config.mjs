import path from "path";
import { fileURLToPath } from "url";

const repoRoot = path.join(path.dirname(fileURLToPath(import.meta.url)), "../..");
const gateway = process.env.TICKR_GATEWAY_URL || "http://127.0.0.1:8080";
const adminService = process.env.TICKR_ADMIN_URL || "http://127.0.0.1:8084";

/** @type {import('next').NextConfig} */
const nextConfig = {
  reactStrictMode: true,
  poweredByHeader: false,
  // Container image: `NEXT_OUTPUT=standalone` emits a minimal server (see deployments/docker/Dockerfile.web).
  ...(process.env.NEXT_OUTPUT === "standalone" ? { output: "standalone", outputFileTracingRoot: repoRoot } : {}),
  async headers() {
    // Strict, same-origin policy. 'unsafe-inline' is required by Next's inline bootstrap scripts;
    // connect-src allows ws(s) to the gateway on another port (browsers do not apply CORS to WebSockets).
    const csp = [
      "default-src 'self'",
      "script-src 'self' 'unsafe-inline'",
      "style-src 'self' 'unsafe-inline'",
      "img-src 'self' data: blob:",
      "font-src 'self' data:",
      "connect-src 'self' ws: wss:",
      "worker-src 'self' blob:",
      "frame-ancestors 'none'",
      "base-uri 'self'",
      "form-action 'self'",
    ].join("; ");
    return [
      {
        source: "/:path*",
        headers: [
          { key: "Content-Security-Policy", value: csp },
          { key: "X-Content-Type-Options", value: "nosniff" },
          { key: "X-Frame-Options", value: "DENY" },
          { key: "Referrer-Policy", value: "no-referrer" },
          { key: "Permissions-Policy", value: "camera=(), microphone=(), geolocation=()" },
        ],
      },
    ];
  },
  // The browser talks only to same-origin paths; Next forwards them to the
  // api-gateway (single backend entry point) and, for /admin only, to
  // market-admin-service. The gateway has no CORS layer, so this proxy is required.
  async rewrites() {
    return [
      { source: "/gw/:path*", destination: `${gateway}/:path*` },
      { source: "/admin-api/:path*", destination: `${adminService}/:path*` },
    ];
  },
};

export default nextConfig;
