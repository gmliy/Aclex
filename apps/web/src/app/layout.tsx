import type { Metadata, Viewport } from "next";
import "./globals.css";
import { AppShell } from "@/components/layout/shell";
import { LocaleProvider } from "@/components/ui/locale-provider";
import { ThemeProvider } from "@/components/ui/theme-provider";
import { ToastProvider } from "@/components/ui/toast-provider";

export const metadata: Metadata = {
  title: "Aclex — 媒体解析与直播录制",
  description: "粘贴链接自动解析下载，开播自动监控录制与媒体资产管理。",
  manifest: "/manifest.webmanifest",
  icons: {
    icon: [
      { url: "/aclex-icon.svg", type: "image/svg+xml" },
      { url: "/aclex-favicon.ico", sizes: "any" },
    ],
    shortcut: "/aclex-favicon.ico",
    apple: [{ url: "/aclex-apple-touch-icon.png", sizes: "180x180", type: "image/png" }],
  },
};

export const viewport: Viewport = {
  width: "device-width",
  initialScale: 1,
  maximumScale: 1,
  viewportFit: "cover",
  themeColor: [
    { media: "(prefers-color-scheme: light)", color: "#ffffff" },
    { media: "(prefers-color-scheme: dark)", color: "#0b0b0d" },
  ],
};

const THEME_INIT_SCRIPT = `(function(){try{var t=localStorage.getItem("aclex_theme");var d=t==="dark"||((!t||t==="system")&&window.matchMedia("(prefers-color-scheme: dark)").matches);if(d)document.documentElement.classList.add("dark");var m=document.querySelector('meta[name="theme-color"]');if(m)m.setAttribute("content",d?"#0b0b0d":"#ffffff");var l=localStorage.getItem("aclex_locale");document.documentElement.lang=l==="en"?"en":"zh-CN";if(window.location.pathname!=="/login"&&!localStorage.getItem("aclex_token")){window.location.replace("/login");}}catch(e){}})();`;

export default function RootLayout({ children }: { children: React.ReactNode }) {
  return (
    <html lang="zh-CN" suppressHydrationWarning>
      <head>
        <meta name="theme-color" content="#ffffff" />
        <script dangerouslySetInnerHTML={{ __html: THEME_INIT_SCRIPT }} />
      </head>
      <body>
        <ThemeProvider>
          <LocaleProvider>
            <ToastProvider>
              <AppShell>{children}</AppShell>
            </ToastProvider>
          </LocaleProvider>
        </ThemeProvider>
      </body>
    </html>
  );
}
