import path from "path"
import { defineConfig } from "vite"
import solidPlugin from "vite-plugin-solid"
import legacy from "@vitejs/plugin-legacy"
import { dynamicBase } from "vite-plugin-dynamic-base"
import { viteStaticCopy } from "vite-plugin-static-copy"
import type { Plugin } from "vite"

// vite-plugin-dynamic-base converts data-src → src in its generateBundle hook,
// but @vitejs/plugin-legacy expects data-src on vite-legacy-polyfill so the
// legacy detection script can read it.  This plugin runs its generateBundle
// after dynamicBase (enforce:post, registered last) and restores data-src.
function fixLegacyPolyfillDataSrc(): Plugin {
  return {
    name: "fix-legacy-polyfill-data-src",
    enforce: "post",
    apply: "build",
    generateBundle(_, bundle) {
      for (const chunk of Object.values(bundle)) {
        if (
          chunk.type === "asset" &&
          chunk.fileName.endsWith(".html") &&
          typeof chunk.source === "string"
        ) {
          chunk.source = chunk.source.replace(
            /("id"\s*:\s*"vite-legacy-polyfill"[^}]*?)"src"\s*:/,
            (match) => match.replace(/"src"\s*:/, '"data-src":'),
          )
        }
      }
    },
  }
}

// monaco-editor >=0.57 worker wrappers load from vs/assets/*.worker-*.js;
// vs/language/** holds unused duplicate legacy workers (~7.7 MB), and *.d.ts
// files are not needed at runtime. Prune them in closeBundle so
// vite-plugin-static-copy preserves the exact vs/ directory structure.
function pruneUnusedStaticAssets(): Plugin {
  let outDir = "dist"
  return {
    name: "prune-unused-static-assets",
    apply: "build",
    configResolved(config) {
      outDir = path.resolve(config.root, config.build.outDir)
    },
    async closeBundle() {
      const fs = await import("fs/promises")
      const monacoDir = path.join(outDir, "static", "monaco-editor")
      await fs.rm(path.join(monacoDir, "vs", "language"), {
        recursive: true,
        force: true,
      })
      const removeDts = async (dir: string) => {
        const entries = await fs
          .readdir(dir, { withFileTypes: true })
          .catch(() => [])
        for (const entry of entries) {
          const full = path.join(dir, entry.name)
          if (entry.isDirectory()) {
            await removeDts(full)
          } else if (entry.name.endsWith(".d.ts")) {
            await fs.rm(full, { force: true })
          }
        }
      }
      await removeDts(monacoDir)
    },
  }
}

const enableLegacy = process.env.VITE_LEGACY === "true"

export default defineConfig({
  resolve: {
    alias: {
      "~": path.resolve(__dirname, "src"),
      // "@solidjs/router": path.resolve(__dirname, "solid-router/src"),
      "solid-icons": path.resolve(__dirname, "node_modules/solid-icons"),
    },
  },
  plugins: [
    solidPlugin(),
    enableLegacy
      ? legacy({
          targets: ["defaults"],
        })
      : null,
    dynamicBase({
      // dynamic public path var string, default window.__dynamic_base__
      publicPath: "window.__dynamic_base__",
      // dynamic load resources on index.html, default false. maybe change default true
      transformIndexHtml: true,
      transformIndexHtmlConfig: {
        insertBodyAfter: true,
      },
    }),
    process.env.VITE_LITE !== "true"
      ? viteStaticCopy({
          targets: [
            {
              src: "node_modules/monaco-editor/min/*",
              dest: "static/monaco-editor",
            },
            {
              src: "node_modules/katex/dist/katex.min.css",
              dest: "static/katex",
            },
            {
              // katex.min.css prefers .woff2 first in every @font-face rule;
              // modern browsers do not need legacy .woff/.ttf copies (~800 KB).
              src: "node_modules/katex/dist/fonts/*.woff2",
              dest: "static/katex/fonts",
            },
            {
              src: "node_modules/mermaid/dist/mermaid.min.js",
              dest: "static/mermaid",
            },
            {
              src: "node_modules/libheif-js/libheif-wasm/libheif.{js,wasm}",
              dest: "static/libheif",
            },
            {
              src: "node_modules/@jellyfin/libass-wasm/dist/js/subtitles-octopus-worker.{js,wasm}",
              dest: "static/libass-wasm",
            },
            {
              src: "src/components/artplayer-plugin-ass/fonts/*",
              dest: "static/fonts",
            },
          ],
        })
      : null,
    process.env.VITE_LITE !== "true" ? pruneUnusedStaticAssets() : null,
    enableLegacy ? fixLegacyPolyfillDataSrc() : null,
  ],
  base: process.env.NODE_ENV === "production" ? "/__dynamic_base__/" : "/",
  // base: "/",
  build: {
    // target: "es2015", //next
    // polyfillDynamicImport: false,
  },
  // experimental: {
  //   renderBuiltUrl: (filename, { type, hostId, hostType }) => {
  //     if (type === "asset") {
  //       return { runtime: `window.OPENLIST_CONFIG.cdn/${filename}` };
  //     }
  //     return { relative: true };
  //   },
  // },
  server: {
    host: "0.0.0.0",
    proxy: {
      "/api": {
        // DEV_PROXY_TARGET 允许 dev 时对接不同后端：
        //   Go 版 OpenList 后端   -> 默认 http://localhost:5244
        //   OpenListNext(TS) 后端 -> DEV_PROXY_TARGET=http://localhost:8787
        target: process.env.DEV_PROXY_TARGET || "http://localhost:5244",
        changeOrigin: true,
        // rewrite: (path) => path.replace(/^\/api/, ""),
      },
    },
  },
})
