import { createRoot } from 'react-dom/client';

import { CookiesProvider } from 'react-cookie';
import App from './App';
import '@fontsource-variable/hanken-grotesk';
import './styles/global.css';
import './styles/prism.css';

import { Config } from './contexts/ConfigContext';
import { startDesktopChrome } from './lib/desktopChrome';
import { isDesktopSession, startDesktopSession } from './lib/desktopSession';
import { watchPageVisibility } from './lib/pageVisibility';
import { watchPopState } from './lib/popStateHold';

declare global {
  const getConfig: () => Config;
}

const container = document.getElementById('root');
const root = createRoot(container!);
const config = getConfig();

watchPageVisibility();
watchPopState();

// Clear stale JWT token when not using builtin auth
if (config.authMode !== 'builtin') {
  localStorage.removeItem('dagu_auth_token');
}

function render(): void {
  root.render(
    <CookiesProvider>
      <App config={config} />
    </CookiesProvider>
  );
}

// A desktop session sends GET <api>/auth/me before any other API request.
if (isDesktopSession()) {
  startDesktopChrome();
  void startDesktopSession(config.apiURL).then(render);
} else {
  render();
}
