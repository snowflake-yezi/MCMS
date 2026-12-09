import { defineConfig } from 'vite'
import react from '@vitejs/plugin-react'
import tailwindcss from '@tailwindcss/vite'

export default defineConfig({
  plugins: [react(), tailwindcss()],
  build: {
    rollupOptions: {
      output: {
        manualChunks(id) {
          const path = id.replaceAll('\\', '/')
          if (/\/node_modules\/(react|react-dom|react-router|react-router-dom|scheduler)\//.test(path)) return 'vendor-react'
          if (/\/node_modules\/@tanstack\/(react-query|query-core)\//.test(path)) return 'vendor-query'
          if (path.includes('/node_modules/lucide-react/')) return 'vendor-icons'
        },
      },
    },
  },
  server: {
    proxy: {
      '/open': 'http://127.0.0.1:8080',
      '/api': 'http://127.0.0.1:8080',
      '/healthz': 'http://127.0.0.1:8080',
    },
  },
})
