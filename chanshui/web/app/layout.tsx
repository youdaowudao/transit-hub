import "./globals.css";
import "./styles/home.css";
import "./styles/report.css";
import "./styles/docs-admin.css";
const hubProfile = process.env.NEXT_PUBLIC_TRANSITHUB === "1";
import BuildGuard from "@/components/BuildGuard";
import DocsLink from "@/components/DocsLink";
import GitHubLink from "@/components/GitHubLink";
import LanguageMenu, { SkipLink } from "@/components/LanguageMenu";
import ThemeMenu from "@/components/ThemeMenu";
import Sidebar from "@/components/Sidebar";
import { I18nProvider } from "@/lib/i18n";
import type { Metadata } from "next";

export const metadata: Metadata = {
  metadataBase: new URL("https://chanshui.dev"),
  title: {
    default: "掺水？模型检测站｜中转站降智与接口审计",
    template: "%s｜掺水？模型检测站",
  },
  description:
    "掺水？模型检测站：面向模型中转站的降智检测、注入大小、缓存读写、工具调用、联网证据与推理表现审计。",
  keywords: [
    "检测站",
    "中转站",
    "降智",
    "模型",
    "模型检测站",
    "模型中转站",
    "接口审计",
    "AI模型检测",
  ],
  alternates: { canonical: "https://chanshui.dev/" },
  openGraph: {
    type: "website",
    url: "https://chanshui.dev/",
    siteName: "掺水？模型检测站",
    title: "掺水？模型检测站｜中转站降智与接口审计",
    description:
      "检测模型中转站的注入大小、缓存链、工具调用、联网证据与推理表现。",
    locale: "zh_CN",
  },
  robots: { index: true, follow: true },
};

export default function RootLayout({
  children,
}: {
  children: React.ReactNode;
}) {
  return (
    <html lang="zh-CN" data-accent="orange" data-mode="light" suppressHydrationWarning>
      <head>
        <meta httpEquiv="Content-Type" content="text/html; charset=utf-8" />
        <script
          dangerouslySetInnerHTML={{
            __html:
              `(() => {
                const root = document.documentElement;
                try {
                  const theme = JSON.parse(localStorage.getItem('chanshui-theme') || '{}');
                  root.dataset.accent = ['orange', 'mint', 'mono'].includes(theme?.accent) ? theme.accent : 'orange';
                  root.dataset.mode = theme?.mode === 'dark' ? 'dark' : 'light';
                } catch {}
                try {
                  const language = localStorage.getItem('chanshui-lang');
                  root.dataset.lang = ['zh', 'zh-Hant', 'en', 'ja', 'ko', 'ru'].includes(language) ? language : 'zh';
                  root.lang = root.dataset.lang === 'zh' ? 'zh-CN' : root.dataset.lang;
                } catch {}
              })();`,
          }}
        />
        <script
          dangerouslySetInnerHTML={{
            __html:
              "window.addEventListener('error',function(e){var t=e.target;if(!t||t.tagName!=='SCRIPT'||!t.src||t.src.indexOf('/_next/static/chunks/')<0)return;var k='chanshui-chunk-reload-at';var last=Number(sessionStorage.getItem(k))||0;if(Date.now()-last<60000)return;sessionStorage.setItem(k,String(Date.now()));location.reload()},true)",
          }}
        />
      </head>
      <body>
        <I18nProvider>
          {!hubProfile && <BuildGuard />}
          <SkipLink />
          {!hubProfile && <Sidebar />}
          {hubProfile ? children : <main className="main" id="main-content">
            <div className="top-tools">
              <DocsLink />
              <LanguageMenu />
              <ThemeMenu />
              <GitHubLink />
            </div>
            {children}
          </main>}
        </I18nProvider>
      </body>
    </html>
  );
}

