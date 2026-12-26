import { defineConfig } from 'vite'
import vue from '@vitejs/plugin-vue'

export default defineConfig({
  plugins:[vue()],
  build:{assetsInlineLimit:0},
  server:{host:'127.0.0.1',strictPort:true},
  preview:{host:'127.0.0.1',strictPort:true},
})
