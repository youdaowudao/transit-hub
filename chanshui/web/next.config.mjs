/** @type {import('next').NextConfig} */
const nextConfig = {
  output: "export",
  images: { unoptimized: true },
  ...(process.env.NEXT_PUBLIC_API_BASE === "/chanshui"
    ? { basePath: "/chanshui", distDir: "out" }
    : { distDir: "out-build" }),
};

export default nextConfig;
