import { defineConfig } from 'vite'
import vue from '@vitejs/plugin-vue'
import { fileURLToPath, URL } from 'node:url'

// 产物 embed 进 Go 单二进制：输出到 ../internal/web/dist，相对路径引用
export default defineConfig({
  root: fileURLToPath(new URL('./', import.meta.url)),
  plugins: [vue()],
  base: './',
  resolve: { alias: { '@': fileURLToPath(new URL('./src', import.meta.url)) } },
  build: {
    outDir: '../internal/web/dist',
    emptyOutDir: true,
    assetsDir: 'assets',
    chunkSizeWarningLimit: 500,
    rollupOptions: {
      output: {
        manualChunks(id) {
          const norm = id.replace(/\\/g, '/')
          if (
            norm.includes('node_modules/vue/') ||
            norm.includes('node_modules/@vue/') ||
            norm.includes('node_modules/vue-router/')
          ) {
            return 'vue-vendor'
          }
          if (norm.includes('/src/i18n/messages/') && !norm.includes('/src/i18n/messages/en')) {
            return 'i18n-zh'
          }
        }
      }
    }
  },
  server: { port: 5173, proxy: { '/api': 'http://127.0.0.1:8080' } }
})
