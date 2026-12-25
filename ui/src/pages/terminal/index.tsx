import { AppBarContext } from '@/contexts/AppBarContext';
import { useAuth, useIsAdmin } from '@/contexts/AuthContext';
import { useConfig } from '@/contexts/ConfigContext';
import { useContext, useEffect, useState } from 'react';
import { I18nText } from '@/i18n/I18nText';
import { I18nTemplate } from '@/i18n/I18nTemplate';
import { EmptyState } from '@/components/PageStates';
import { WebTerminal } from '@/features/terminal/WebTerminal';
import { Lock, SquareTerminal } from 'lucide-react';

/** A shell on the host of this server, for an admin. */
export default function TerminalPage() {
  const config = useConfig();
  const { user } = useAuth();
  const isAdmin = useIsAdmin();
  const { setTitle } = useContext(AppBarContext);
  // Each session of the terminal is a new shell.
  const [session, setSession] = useState(0);

  useEffect(() => {
    setTitle('Terminal');
  }, [setTitle]);

  if (!isAdmin) {
    return (
      <EmptyState
        headingLevel={1}
        icon={<Lock />}
        title={
          <I18nText text={'You do not have permission to access this page.'} />
        }
      />
    );
  }

  if (!config.terminalEnabled) {
    return (
      <EmptyState
        headingLevel={1}
        icon={<SquareTerminal />}
        title={<I18nText text={'Terminal is turned off'} />}
        description={
          <I18nTemplate
            text="Set {setting} on the server to enable it."
            values={{
              setting: (
                <code>
                  {config.tunnelBlocksTerminal
                    ? 'DAGU_TUNNEL_ALLOW_TERMINAL=true'
                    : 'DAGU_TERMINAL_ENABLED=true'}
                </code>
              ),
            }}
          />
        }
      />
    );
  }

  return (
    <div className="flex h-full flex-col gap-2">
      <div>
        <h1 className="text-2xl font-semibold tracking-[-0.01em]">
          <I18nText text={'Terminal'} />
        </h1>
        <p className="text-sm text-muted-foreground">
          <I18nText
            text="Interactive shell connection to local server as {username}"
            values={{ username: user?.username || 'admin' }}
          />
        </p>
      </div>
      <WebTerminal
        key={session}
        onReopen={() => setSession((count) => count + 1)}
        className="min-h-[400px] flex-1"
      />
    </div>
  );
}
