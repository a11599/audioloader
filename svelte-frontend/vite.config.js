import { svelte } from '@sveltejs/vite-plugin-svelte'
import { defineConfig } from 'vite'

// https://vite.dev/config/
// The Go server serves its embedded production build at /static/,
// so built asset URLs must be prefixed with that path. Override with BASE_URL=/x/ npm run build.
export default defineConfig(({ command }) => ({
  base: process.env.BASE_URL || (command === 'build' ? '/static/' : '/'),
  // Keep generated bundles separate from public images in assets/.
  build: { assetsDir: 'app' },
  plugins: [svelte()],
}))
