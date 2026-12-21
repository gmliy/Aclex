/** @type {import('next').NextConfig} */
const apiInternalUrl = (process.env.API_INTERNAL_URL || "").replace(/\/+$/, "");
const parsedProxyTimeout = Number.parseInt(process.env.API_PROXY_TIMEOUT_MS || "", 10);
const proxyTimeoutMs =
  Number.isFinite(parsedProxyTimeout) && parsedProxyTimeout >= 30000 ? parsedProxyTimeout : 3600000;

const nextConfig = {
  output: "standalone",
  reactStrictMode: true,
  async headers() {
    return [
      {
        // HTML must never be cached: after a deploy, stale HTML references
        // deleted JS chunks and Safari loops/crashes on chunk load errors.
        source: "/((?!_next/static|_next/image|favicon.ico|aclex-favicon.ico|manifest.webmanifest).*)",
        headers: [{ key: "Cache-Control", value: "no-store, must-revalidate" }],
      },
    ];
  },
  ...(apiInternalUrl
    ? {
        experimental: {
          proxyTimeout: proxyTimeoutMs,
        },
        async rewrites() {
          return [
            {
              source: "/api/:path*",
              destination: `${apiInternalUrl}/api/:path*`,
            },
          ];
        },
      }
    : {}),
};

export default nextConfig;
