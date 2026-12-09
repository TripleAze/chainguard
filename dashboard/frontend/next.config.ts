import type { NextConfig } from "next";

const nextConfig: NextConfig = {
  output: "standalone",
  async rewrites() {
    // Local development keeps browser calls same-origin while proxying /api to Go.
    if (process.env.NODE_ENV === "development") {
      const backend = process.env.BACKEND_INTERNAL_URL ?? "http://localhost:8080";
      return [{ source: "/api/:path*", destination: `${backend}/api/:path*` }];
    }
    return [];
  },
};

export default nextConfig;
