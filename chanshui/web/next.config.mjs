import { readFileSync } from "node:fs";

const hosted = process.env.NEXT_PUBLIC_API_BASE === "/chanshui" || process.env.NEXT_PUBLIC_TRANSITHUB === "1";
const tag = (() => {
  try {
    return readFileSync(new URL("../UPSTREAM_VERSION", import.meta.url), "utf8").match(/^tag=(.+)$/m)?.[1]?.trim() || "";
  } catch {
    return "";
  }
})();

/** @type {import('next').NextConfig} */
const nextConfig = {
  output: "export",
  images: { unoptimized: true },
  ...(hosted
    ? { basePath: "/chanshui", distDir: "out", ...(process.env.NEXT_PUBLIC_TRANSITHUB === "1" ? { experimental: { cpus: 1 } } : {}), env: { NEXT_PUBLIC_API_BASE: "/chanshui", NEXT_PUBLIC_CHANSHUI_VERSION: process.env.NEXT_PUBLIC_CHANSHUI_VERSION || tag } }
    : { distDir: "out-build" }),
};

export default nextConfig;
