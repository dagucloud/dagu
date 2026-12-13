// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

// The recorder and the desktop window must agree on the same key, including
// when Option or Shift changes the character that the keyboard produces.
const desktopKeys = (() => {
  const mac = /mac/i.test(navigator.platform);
  const defaults = mac ? {
    palette: 'Meta+K', back: 'Meta+[', forward: 'Meta+]', reload: 'Meta+R',
    settings: 'Meta+,', help: 'Meta+/',
  } : {
    palette: 'Control+K', back: 'Alt+ArrowLeft', forward: 'Alt+ArrowRight',
    reload: 'Control+R',
  };
  const labels = {
    palette: 'Command palette', back: 'Go back', forward: 'Go forward',
    reload: 'Reload page', settings: 'Desktop settings', help: 'Keyboard shortcuts',
  };
  const symbols = { Meta: '⌘', Control: mac ? '⌃' : 'Ctrl', Shift: mac ? '⇧' : 'Shift',
    Alt: mac ? '⌥' : 'Alt', ArrowLeft: '←', ArrowRight: '→', ArrowUp: '↑', ArrowDown: '↓' };
  const punctuation = { Comma: ',', Slash: '/', Period: '.', BracketLeft: '[', BracketRight: ']' };

  function chord(event) {
    if (event.isComposing || event.getModifierState('AltGraph')) return;
    const { metaKey, ctrlKey, altKey, shiftKey, key, code } = event;
    if (!(metaKey || ctrlKey || altKey) || (metaKey && ctrlKey)) return;
    let base = key.length === 1 ? key.toUpperCase() : key;
    if (!/^[A-Z0-9,./\[\]]$/.test(base) && !/^Arrow(Left|Right|Up|Down)$/.test(base)) {
      base = punctuation[code] || /^(?:Key|Digit)([A-Z0-9])$/.exec(code)?.[1];
    }
    if (!base) return;
    return [metaKey && 'Meta', ctrlKey && 'Control', altKey && 'Alt', shiftKey && 'Shift', base]
      .filter(Boolean).join('+');
  }

  function display(binding) {
    const parts = binding.split('+');
    if (mac && parts[0] === 'Meta') {
      const key = parts.pop();
      parts.push(parts.shift(), key);
    }
    return parts.map(part => symbols[part] || part).join(mac ? '' : '+');
  }

  function actionFor(key, bindings) {
    const match = Object.keys(defaults).find(id => (bindings[id] || defaults[id]) === key);
    if (match) return match;
    if (mac && !bindings.back && key === 'Alt+ArrowLeft') return 'back';
    if (mac && !bindings.forward && key === 'Alt+ArrowRight') return 'forward';
  }

  return { mac, defaults, labels, chord, display, actionFor };
})();
