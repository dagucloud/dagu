import { defineConfig } from 'vitest/config';
import path from 'path';

export default defineConfig({
  test: {
    environment: 'jsdom',
    setupFiles: ['./src/test/setup.ts'],
    include: ['src/**/__tests__/**/*.{test,spec}.{ts,tsx}'],
    // A worker runs its files one after another in one process and one DOM,
    // so a file does not pay for a fresh process, DOM, and import of every
    // dependency. The setup file gives each file fresh app modules and its
    // own mocks, and resets the globals that a file leaves behind.
    isolate: false,
    // Tests often wait on timers and promises, so a worker for each core
    // keeps the cores busy. The default leaves one core to the main process.
    maxWorkers: '100%',
    // monaco-editor declares only a `module` entry, which the test resolver
    // does not read. The alias lets a test mock it.
    alias: [
      {
        find: /^monaco-editor$/,
        replacement: 'monaco-editor/esm/vs/editor/editor.api.js',
      },
    ],
  },
  resolve: {
    alias: {
      '@': path.resolve(__dirname, './src'),
    },
  },
});
