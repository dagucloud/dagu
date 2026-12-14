// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { act, fireEvent, render, screen, within } from '@testing-library/react';
import userEvent from '@/test/userEvent';
import { createRef } from 'react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { NodeStatus } from '@/api/v1/schema';
import { UserPreferencesProvider } from '@/contexts/UserPreference';
import type { CanvasViewHandle, VisualCanvasProps } from '../../contracts';
import {
  catalogSample,
  detailsArraySteps,
  modelArraySteps,
  namesArraySteps,
} from '../../testing/fixtures';
import { launcherStates } from '../../launchers/model';
import { useCanvasActions, type CanvasActions } from '../context';
import { CanvasOverlayInsetContext } from '../overlayInset';
import { CanvasToolbarHostContext } from '../toolbarHost';
import { buildCanvasGraph } from '../graph';
import { CANVAS_DETAILS_KEY } from '../useCanvasDetails';
import { statusCardClass } from '../statusStyle';
import { agentColumns } from '../layout';
import {
  SLOT_CARD_LINE,
  SUB_ICON_SIZE,
  SUB_LEAF_HEIGHT,
  SUB_LEAF_WIDTH,
} from '../subRow';
import { AUTO_FIT_SETTLE_MS } from '../useAutoFit';
import { neighbourStep } from '../neighbours';
import type { CanvasKeyHandlers } from '../useCanvasKeymap';
import { EDGE_HOVER_SETTLE_MS } from '../engine/edgeParts';
import { VisualCanvas } from '../VisualCanvas';
import { makeModel, makeNames, makeStep } from './fixtures';

// The keys of copy, paste, zoom and arrows are bound later; the tests call
// the handlers that the canvas gives to the keymap.
const keymap = vi.hoisted(() => ({
  handlers: null as CanvasKeyHandlers | null,
}));
vi.mock('../useCanvasKeymap', async (importOriginal) => {
  const original = await importOriginal<typeof import('../useCanvasKeymap')>();
  return {
    ...original,
    useCanvasKeymap: (...args: Parameters<typeof original.useCanvasKeymap>) => {
      keymap.handlers = args[1];
      original.useCanvasKeymap(...args);
    },
  };
});
vi.mock('../neighbours', async (importOriginal) => ({
  ...(await importOriginal<typeof import('../neighbours')>()),
  neighbourStep: vi.fn(() => null),
}));
// Counts the user moves that reach the auto-fit of the canvas.
const autoFit = vi.hoisted(() => ({ moves: 0 }));
vi.mock('../useAutoFit', async (importOriginal) => {
  const original = await importOriginal<typeof import('../useAutoFit')>();
  return {
    ...original,
    useAutoFit: (...args: Parameters<typeof original.useAutoFit>) => {
      const fit = original.useAutoFit(...args);
      return {
        ...fit,
        onUserMove: () => {
          autoFit.moves += 1;
          fit.onUserMove();
        },
      };
    },
  };
});

function keyHandlers(): CanvasKeyHandlers {
  if (!keymap.handlers) {
    throw new Error('no key handlers');
  }
  return keymap.handlers;
}

const graph = buildCanvasGraph({
  model: modelArraySteps,
  names: namesArraySteps,
  details: detailsArraySteps,
  issues: { byStep: {}, dag: [] },
});

function renderCanvas(overrides: Partial<VisualCanvasProps> = {}) {
  const props: VisualCanvasProps = {
    graph,
    direction: 'LR',
    selected: null,
    frozen: false,
    readOnly: false,
    catalog: catalogSample,
    onSelect: vi.fn(),
    onEdit: vi.fn(),
    onCommand: vi.fn(),
    onDirectionChange: vi.fn(),
    ...overrides,
  };
  const view = render(
    <UserPreferencesProvider>
      <VisualCanvas {...props} />
    </UserPreferencesProvider>
  );
  return { ...view, props };
}

describe('VisualCanvas keyboard access', () => {
  // The canvas is a tab stop: it shows a focus ring and says how it works.
  // The ring marks a canvas that Tab reached; a click, and a key pressed
  // after it, show none.
  it('shows a focus ring when Tab reaches it, and describes its keys', () => {
    renderCanvas();
    const region = screen.getByRole('region', { name: 'Workflow canvas' });
    fireEvent.pointerDown(region);
    act(() => region.focus());
    fireEvent.keyDown(region, { key: 'Escape' });
    expect(region).not.toHaveClass('ring-2');
    act(() => region.blur());

    fireEvent.keyDown(document, { key: 'Tab' });
    act(() => region.focus());
    expect(region).toHaveClass('ring-2');
    const hint = document.getElementById(
      region.getAttribute('aria-describedby') ?? ''
    );
    expect(hint).toHaveTextContent('Arrow keys select a step, Enter opens it');
  });
});

function pressKey(key: string) {
  fireEvent.keyDown(screen.getByTestId('ve-canvas'), { key });
}

function nodeWrapper(key: string): HTMLElement {
  const wrapper = nodeCard(key).closest<HTMLElement>('[data-flow-node]');
  if (!wrapper) {
    throw new Error(`no node wrapper for ${key}`);
  }
  return wrapper;
}

function edgeElement(id: string): HTMLElement {
  const element = document.querySelector<HTMLElement>(
    `[data-flow-edge="${id}"]`
  );
  if (!element) {
    throw new Error(`no edge ${id}`);
  }
  return element;
}

// Some tests hover with fake timers.
afterEach(() => {
  vi.useRealTimers();
});

// The buttons of an edge mount after a short hover.
function hoverEdge(id: string) {
  fireEvent.mouseEnter(
    edgeElement(id).querySelector('path[data-flow-edge-interaction]')!
  );
  act(() => vi.advanceTimersByTime(EDGE_HOVER_SETTLE_MS));
}

function nodeCard(key: string): HTMLElement {
  return screen.getByTestId(`ve-canvas-node-${key}`);
}

function pointer(
  target: Element | Window,
  type: 'pointerdown' | 'pointermove' | 'pointerup',
  x: number,
  y: number
) {
  act(() => {
    target.dispatchEvent(
      new MouseEvent(type, {
        bubbles: true,
        cancelable: true,
        clientX: x,
        clientY: y,
        button: 0,
      })
    );
  });
}

const emptyGraph = { nodes: [], edges: [], editableEdges: true };

describe('VisualCanvas', () => {
  it('shows one card for each step', () => {
    renderCanvas();
    for (const node of graph.nodes) {
      expect(nodeCard(node.key)).toBeInTheDocument();
    }
  });

  it('selects a step on click and clears on the pane', () => {
    const { props, container } = renderCanvas();
    fireEvent.click(nodeCard('steps[1]'));
    expect(props.onSelect).toHaveBeenLastCalledWith('steps[1]');
    const pane = container.querySelector('[data-flow-root]');
    expect(pane).not.toBeNull();
    fireEvent.click(pane as Element);
    expect(props.onSelect).toHaveBeenLastCalledWith(null);
  });

  it('opens the inspector on double click', () => {
    const { props } = renderCanvas();
    fireEvent.doubleClick(nodeCard('steps[0]'));
    expect(props.onCommand).toHaveBeenCalledWith({
      kind: 'openInspector',
      step: 'steps[0]',
    });
  });

  it('never emits an edit on its own', () => {
    const { props } = renderCanvas({ selected: 'steps[1]' });
    expect(props.onEdit).not.toHaveBeenCalled();
  });

  it('switches the layout direction', () => {
    const { props } = renderCanvas();
    const lr = screen.getByLabelText('Left to right');
    expect(lr).toHaveAttribute('aria-pressed', 'true');
    fireEvent.click(screen.getByLabelText('Top to bottom'));
    expect(props.onDirectionChange).toHaveBeenCalledWith('TB');
  });

  // A click on the direction that is already active aligns the steps again:
  // the cards that the user moved return to the automatic layout.
  it('aligns the steps again when the active direction is clicked', () => {
    const { props } = renderCanvas();
    const before = nodeWrapper('steps[2]').style.transform;
    pointer(nodeCard('steps[2]'), 'pointerdown', 10, 10);
    pointer(window, 'pointermove', 210, 160);
    pointer(window, 'pointerup', 210, 160);
    const moved = nodeWrapper('steps[2]').style.transform;
    expect(moved).not.toBe(before);

    const lr = screen.getByLabelText('Left to right');
    expect(lr).toHaveAttribute('title', 'Re-align the steps');
    // A real click starts with a pointer down, which ends a drag.
    fireEvent.pointerDown(lr);
    fireEvent.click(lr);
    expect(nodeWrapper('steps[2]').style.transform).toBe(before);
    // The direction did not change: the host hears nothing.
    expect(props.onDirectionChange).not.toHaveBeenCalled();

    // The other direction is a change for the host.
    fireEvent.pointerDown(screen.getByLabelText('Top to bottom'));
    fireEvent.click(screen.getByLabelText('Top to bottom'));
    expect(props.onDirectionChange).toHaveBeenCalledWith('TB');
  });

  it('keeps positions when only a label changes', () => {
    const { props, rerender } = renderCanvas();
    const before = nodeWrapper('steps[2]').style.transform;
    const renamed = {
      ...graph,
      nodes: graph.nodes.map((node) =>
        node.key === 'steps[1]' ? { ...node, label: 'renamed' } : node
      ),
    };
    rerender(
      <UserPreferencesProvider>
        <VisualCanvas {...props} graph={renamed} />
      </UserPreferencesProvider>
    );
    expect(nodeWrapper('steps[2]').style.transform).toBe(before);
    rerender(
      <UserPreferencesProvider>
        <VisualCanvas {...props} graph={renamed} direction="TB" />
      </UserPreferencesProvider>
    );
    expect(nodeWrapper('steps[2]').style.transform).not.toBe(before);
  });

  it('makes handles connectable only when edges are editable', () => {
    const { container, rerender, props } = renderCanvas();
    const connectable = () =>
      container.querySelectorAll('[data-flow-handle][data-connectable="true"]')
        .length;
    expect(connectable()).toBeGreaterThan(0);
    rerender(
      <UserPreferencesProvider>
        <VisualCanvas {...props} readOnly />
      </UserPreferencesProvider>
    );
    expect(connectable()).toBe(0);
    rerender(
      <UserPreferencesProvider>
        <VisualCanvas {...props} graph={{ ...graph, editableEdges: false }} />
      </UserPreferencesProvider>
    );
    expect(connectable()).toBe(0);
  });

  it('deletes the selected step with rewire', () => {
    const { props } = renderCanvas({ selected: 'steps[1]' });
    pressKey('Delete');
    expect(props.onEdit).toHaveBeenCalledWith({
      kind: 'deleteStep',
      step: 'steps[1]',
      rewire: true,
    });
  });

  it('opens the selected step on Enter and clears on Escape', () => {
    const { props } = renderCanvas({ selected: 'steps[2]' });
    pressKey('Enter');
    expect(props.onCommand).toHaveBeenCalledWith({
      kind: 'openInspector',
      step: 'steps[2]',
    });
    pressKey('Escape');
    expect(props.onSelect).toHaveBeenLastCalledWith(null);
  });

  // The host closes its open details view on Escape: the canvas must not
  // consume the key first.
  it('leaves Escape to the host with escapeToHost', () => {
    const { props } = renderCanvas({
      selected: 'steps[2]',
      escapeToHost: true,
    });
    const passed = fireEvent.keyDown(screen.getByTestId('ve-canvas'), {
      key: 'Escape',
    });
    expect(passed).toBe(true);
    expect(props.onSelect).not.toHaveBeenCalled();
  });

  it('stops the auto-fit when a zoom button moves the view', () => {
    renderCanvas();
    autoFit.moves = 0;
    fireEvent.click(screen.getByRole('button', { name: 'Zoom in' }));
    fireEvent.click(screen.getByTestId('flow-zoom-reset'));
    expect(autoFit.moves).toBe(2);
    fireEvent.click(screen.getByRole('button', { name: 'Fit view' }));
    expect(autoFit.moves).toBe(2);
  });

  // A click on a link neither selects it nor changes the selected step: the
  // panels that follow the step stay as they are. The link is removed from
  // its own button or its menu.
  it('keeps the selected step when a dependency edge is clicked', () => {
    const { props } = renderCanvas({ selected: 'steps[2]' });
    fireEvent.click(edgeElement('depends:steps[0]->steps[1]'));
    expect(props.onSelect).not.toHaveBeenCalled();
    pressKey('Backspace');
    expect(props.onEdit).toHaveBeenCalledWith({
      kind: 'deleteStep',
      step: 'steps[2]',
      rewire: true,
    });
    expect(props.onEdit).not.toHaveBeenCalledWith(
      expect.objectContaining({ kind: 'removeDependency' })
    );
  });

  it('never deletes an inferred edge', () => {
    const { props } = renderCanvas();
    fireEvent.click(edgeElement('inferred:steps[0]->steps[2]'));
    pressKey('Delete');
    expect(props.onEdit).not.toHaveBeenCalled();
  });

  it('runs and deletes a step from its toolbar', () => {
    const { props } = renderCanvas();
    fireEvent.pointerEnter(nodeWrapper('steps[1]'));
    const toolbar = within(nodeWrapper('steps[1]'));
    fireEvent.click(toolbar.getByLabelText('Run step'));
    expect(props.onCommand).toHaveBeenCalledWith({
      kind: 'runStep',
      step: 'steps[1]',
    });
    fireEvent.click(toolbar.getByLabelText('Delete'));
    expect(props.onEdit).toHaveBeenCalledWith({
      kind: 'deleteStep',
      step: 'steps[1]',
      rewire: true,
    });
  });

  it('asks the host for a step after the selected step', () => {
    const onAddStep = vi.fn();
    const { props } = renderCanvas({ selected: 'steps[0]', onAddStep });
    pressKey('n');
    expect(onAddStep).toHaveBeenCalledWith({ mode: 'after' });
    expect(props.onEdit).not.toHaveBeenCalled();
    expect(screen.queryByRole('combobox')).toBeNull();
  });

  it('asks the host for a step on a dependency edge', () => {
    vi.useFakeTimers();
    const onAddStep = vi.fn();
    renderCanvas({ onAddStep });
    // Only the hovered edge has its buttons.
    expect(screen.queryAllByLabelText('Insert a step here')).toHaveLength(0);
    hoverEdge('depends:steps[0]->steps[1]');
    const buttons = screen.getAllByLabelText('Insert a step here');
    expect(buttons).toHaveLength(1);
    fireEvent.click(buttons[0]!);
    expect(onAddStep).toHaveBeenCalledWith({
      mode: 'insert',
      edgeId: 'depends:steps[0]->steps[1]',
    });
  });

  // Every edit path of the canvas, tried on a canvas that must not edit.
  it.each([
    ['frozen', { frozen: true }],
    ['read-only', { readOnly: true }],
  ] as const)('a %s canvas never calls onEdit', (_, state) => {
    const { props } = renderCanvas({ selected: 'steps[1]', ...state });
    pressKey('Delete');
    pressKey('n');
    expect(screen.queryByRole('combobox')).toBeNull();
    // No Add step button in the canvas.
    expect(screen.queryByText('Add step')).toBeNull();
    expect(screen.queryAllByLabelText('Insert a step here')).toHaveLength(0);
    expect(
      within(nodeWrapper('steps[1]')).queryByLabelText('Delete')
    ).toBeNull();
    expect(screen.queryAllByTestId('ve-canvas-stalk')).toHaveLength(0);
    expect(screen.queryAllByLabelText('Remove dependency')).toHaveLength(0);
    fireEvent.click(edgeElement('depends:steps[0]->steps[1]'));
    pressKey('Backspace');
    expect(props.onEdit).not.toHaveBeenCalled();
  });

  it('opens the list of steps from the stalk of the sink step', () => {
    const onAddStep = vi.fn();
    renderCanvas({ onAddStep });
    // Only publish ends its branch.
    expect(screen.getAllByTestId('ve-canvas-stalk')).toHaveLength(1);
    fireEvent.click(
      within(nodeWrapper('steps[2]')).getByRole('button', {
        name: 'Add a step',
      })
    );
    expect(onAddStep).toHaveBeenCalledWith({
      mode: 'child',
      source: 'steps[2]',
    });
  });

  // parity:canvas-drop-to-add
  it('opens the list of steps for a link dropped on empty space', () => {
    const onAddStep = vi.fn();
    const { props } = renderCanvas({ onAddStep });
    const handle = nodeWrapper('steps[1]').querySelector(
      '[data-flow-handle][data-handle-id="source"]'
    )!;
    pointer(handle, 'pointerdown', 0, 0);
    pointer(window, 'pointermove', -4000, -4000);
    pointer(window, 'pointerup', -4000, -4000);
    expect(onAddStep).toHaveBeenCalledWith({
      mode: 'child',
      source: 'steps[1]',
    });
    expect(props.onEdit).not.toHaveBeenCalled();
  });

  it('removes a dependency from the trash of its edge', () => {
    vi.useFakeTimers();
    const { props } = renderCanvas();
    // A trash on a dependency edge; none on an inferred one.
    hoverEdge('depends:steps[1]->steps[2]');
    const trash = screen.getAllByLabelText('Remove dependency');
    expect(trash).toHaveLength(1);
    fireEvent.click(trash[0]!);
    expect(props.onEdit).toHaveBeenCalledWith({
      kind: 'removeDependency',
      step: 'steps[2]',
      dependsOn: 'steps[1]',
    });
  });

  it('offers the first step on an empty canvas that can edit', () => {
    const onAddStep = vi.fn();
    renderCanvas({ graph: emptyGraph, onAddStep });
    fireEvent.click(screen.getByRole('button', { name: /Add first step/ }));
    expect(onAddStep).toHaveBeenCalledWith({ mode: 'first' });
    expect(screen.queryByText('No steps')).toBeNull();
  });

  it('does nothing when a step is added without a host', () => {
    const { props } = renderCanvas({ graph: emptyGraph });
    fireEvent.click(screen.getByRole('button', { name: /Add first step/ }));
    expect(screen.queryByRole('combobox')).toBeNull();
    expect(props.onEdit).not.toHaveBeenCalled();
  });

  it.each([
    ['frozen', { frozen: true }],
    ['read-only', { readOnly: true }],
  ] as const)('an empty %s canvas only says it has no steps', (_, state) => {
    renderCanvas({ graph: emptyGraph, ...state });
    expect(screen.getByTestId('ve-canvas-empty')).toHaveTextContent('No steps');
    expect(screen.queryByText('Add first step')).toBeNull();
  });

  it('shows no tile when the graph has steps', () => {
    renderCanvas();
    expect(screen.queryByTestId('ve-canvas-empty')).toBeNull();
  });

  it('keeps the browser menu on an edge of a read-only canvas', () => {
    renderCanvas({ readOnly: true });
    const shown = fireEvent.contextMenu(
      edgeElement('depends:steps[0]->steps[1]')
    );
    expect(shown).toBe(true);
    expect(screen.queryByRole('menu')).toBeNull();
  });

  it('opens the edge menu of a canvas that can edit', () => {
    renderCanvas();
    const shown = fireEvent.contextMenu(
      edgeElement('depends:steps[0]->steps[1]')
    );
    expect(shown).toBe(false);
    expect(screen.getByRole('menu')).toBeInTheDocument();
  });

  it('shows the frozen banner and keeps commands', () => {
    const { props } = renderCanvas({ frozen: true, selected: 'steps[0]' });
    expect(screen.getByRole('status')).toHaveTextContent(
      'YAML has errors: the canvas shows the last valid version'
    );
    pressKey('Enter');
    expect(props.onCommand).toHaveBeenCalledWith({
      kind: 'openInspector',
      step: 'steps[0]',
    });
  });

  // The run snapshot has a lock in its bar: one read-only marker only.
  it('drops the read-only chip when the host shows its own marker', () => {
    renderCanvas({ readOnly: true, hideReadOnlyChip: true });
    expect(screen.queryByText('Read-only')).toBeNull();
  });

  // A read-only canvas (a run) shows only what observes: fit, direction,
  // export and filter. Run step stays in the context menu.
  it('keeps open but no run, delete or Add step on a read-only canvas', () => {
    const { props } = renderCanvas({ readOnly: true });
    expect(screen.getByText('Read-only')).toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Add step' })).toBeNull();
    expect(
      screen.getByRole('button', { name: 'Top to bottom' })
    ).toBeInTheDocument();
    fireEvent.pointerEnter(nodeWrapper('steps[2]'));
    const toolbar = within(nodeWrapper('steps[2]'));
    expect(toolbar.queryByLabelText('Run step')).toBeNull();
    expect(toolbar.queryByLabelText('Delete')).toBeNull();
    fireEvent.click(toolbar.getByLabelText('Open step'));
    expect(props.onCommand).toHaveBeenCalledWith({
      kind: 'openInspector',
      step: 'steps[2]',
    });
  });

  it('hides the frozen banner for a host and keeps the frozen style', () => {
    const { container } = renderCanvas({
      frozen: true,
      hideFrozenNotice: true,
    });
    expect(screen.queryByRole('status')).toBeNull();
    const frozen = container.querySelector('[data-frozen]');
    expect(frozen).not.toBeNull();
    expect(frozen).toHaveClass('grayscale');
  });

  // The toolbar content renders inside the context of the canvas.
  function probeActions(overrides: Partial<VisualCanvasProps>) {
    const seen: { current: CanvasActions | null } = { current: null };
    function Probe() {
      seen.current = useCanvasActions();
      return null;
    }
    const view = renderCanvas({ toolbarEnd: <Probe />, ...overrides });
    return { ...view, actions: () => seen.current! };
  }

  it('gives the run gates, the clipboard state and rename to the nodes', () => {
    const gates = {
      canRunStep: true,
      canRetry: () => false,
      canSetStatus: () => false,
      hasSubRuns: () => false,
    };
    const { actions, props } = probeActions({
      stepCommandGates: gates,
      canPaste: true,
    });
    expect(actions().stepCommandGates).toBe(gates);
    expect(actions().clipboard).toEqual({ canPaste: true });
    // Rename opens the name field over the node; the host gets no command.
    act(() => actions().onRename?.('steps[1]'));
    expect(screen.getByRole('textbox', { name: 'Step name' })).toHaveValue(
      'transform'
    );
    expect(props.onCommand).not.toHaveBeenCalled();
  });

  it('gives no paste and no rename to a canvas that cannot edit', () => {
    const { actions } = probeActions({ canPaste: true, readOnly: true });
    expect(actions().clipboard).toEqual({ canPaste: false });
    expect(actions().onRename).toBeUndefined();
    expect(actions().stepCommandGates).toBeUndefined();
  });

  // parity:test-ve-canvas
  it('sends copy, paste and duplicate to the host', () => {
    const { props } = renderCanvas({ selected: 'steps[1]' });
    act(() => keyHandlers().copy?.());
    act(() => keyHandlers().paste?.('- run: echo'));
    act(() => keyHandlers().duplicate?.());
    expect(props.onCommand).toHaveBeenCalledWith({ kind: 'copy' });
    expect(props.onCommand).toHaveBeenCalledWith({
      kind: 'paste',
      text: '- run: echo',
    });
    expect(props.onCommand).toHaveBeenCalledWith({ kind: 'duplicate' });
  });

  it('sends no paste and no duplicate from a canvas that cannot edit', () => {
    const { props } = renderCanvas({ selected: 'steps[1]', readOnly: true });
    act(() => keyHandlers().paste?.('- run: echo'));
    act(() => keyHandlers().duplicate?.());
    act(() => keyHandlers().copy?.());
    expect(props.onCommand).toHaveBeenCalledTimes(1);
    expect(props.onCommand).toHaveBeenCalledWith({ kind: 'copy' });
  });

  it('moves the selection to the neighbour of the arrow', () => {
    const neighbour = vi.mocked(neighbourStep);
    neighbour.mockReturnValueOnce('steps[2]');
    const { props } = renderCanvas({ selected: 'steps[1]' });
    act(() => keyHandlers().navDown?.());
    expect(neighbour).toHaveBeenLastCalledWith(graph, 'steps[1]', 'down', 'LR');
    expect(props.onSelect).toHaveBeenLastCalledWith('steps[2]');
    act(() => keyHandlers().navLeft?.());
    expect(neighbour).toHaveBeenLastCalledWith(graph, 'steps[1]', 'left', 'LR');
    // No neighbour: the selection stays.
    expect(props.onSelect).toHaveBeenCalledTimes(1);
  });

  describe('view handle', () => {
    const sizes = { width: 1000, height: 400 };
    let saved: [PropertyDescriptor | undefined, PropertyDescriptor | undefined];

    beforeEach(() => {
      sizes.width = 1000;
      sizes.height = 400;
      saved = [
        Object.getOwnPropertyDescriptor(HTMLElement.prototype, 'clientWidth'),
        Object.getOwnPropertyDescriptor(HTMLElement.prototype, 'clientHeight'),
      ];
      Object.defineProperty(HTMLElement.prototype, 'clientWidth', {
        configurable: true,
        get: () => sizes.width,
      });
      Object.defineProperty(HTMLElement.prototype, 'clientHeight', {
        configurable: true,
        get: () => sizes.height,
      });
    });

    afterEach(() => {
      for (const [index, key] of ['clientWidth', 'clientHeight'].entries()) {
        const descriptor = saved[index];
        if (descriptor) {
          Object.defineProperty(HTMLElement.prototype, key, descriptor);
        } else {
          delete (HTMLElement.prototype as unknown as Record<string, unknown>)[
            key
          ];
        }
      }
    });

    function viewport() {
      const match =
        /translate\((-?[\d.]+)px, (-?[\d.]+)px\) scale\(([\d.]+)\)/.exec(
          screen.getByTestId('flow-layer').style.transform
        );
      if (!match) {
        throw new Error('no viewport');
      }
      return {
        x: Number(match[1]),
        y: Number(match[2]),
        zoom: Number(match[3]),
      };
    }

    function renderWithView(overrides: Partial<VisualCanvasProps> = {}) {
      const viewRef = createRef<CanvasViewHandle>();
      const view = renderCanvas({ viewRef, ...overrides });
      if (!viewRef.current) {
        throw new Error('no view handle');
      }
      return { ...view, view: viewRef.current };
    }

    // parity:canvas-selection
    it('zooms to a level inside the limits and reads it back', () => {
      const { view } = renderWithView();
      act(() => view.zoomTo(1));
      expect(view.getZoom()).toBe(1);
      expect(viewport().zoom).toBe(1);
      act(() => view.zoomTo(1.5));
      expect(view.getZoom()).toBe(1.5);
      act(() => view.zoomTo(50));
      expect(view.getZoom()).toBe(4);
      act(() => view.zoomTo(0.001));
      expect(view.getZoom()).toBe(0.05);
      // A level between two steps lands on the nearest step.
      act(() => view.zoomTo(1.1));
      expect(view.getZoom()).toBe(1);
      act(() => view.zoomTo(1.4));
      expect(view.getZoom()).toBe(1.5);
    });

    // The zoom keys, like the buttons, move one step of the ladder.
    it('moves one ladder step with the zoom keys', () => {
      const { view } = renderWithView();
      act(() => view.zoomTo(1));
      act(() => keyHandlers().zoomIn?.());
      expect(view.getZoom()).toBe(1.25);
      act(() => keyHandlers().zoomIn?.());
      expect(view.getZoom()).toBe(1.5);
      act(() => keyHandlers().zoomOut?.());
      act(() => keyHandlers().zoomOut?.());
      act(() => keyHandlers().zoomOut?.());
      expect(view.getZoom()).toBe(0.75);
      act(() => keyHandlers().zoomReset?.());
      expect(view.getZoom()).toBe(1);
    });

    it('fits the same each time', () => {
      const { view } = renderWithView();
      const first = viewport();
      act(() => view.zoomTo(3));
      act(() => view.fitView());
      expect(viewport()).toEqual(first);
    });

    // The launchers arrive after the first layout and push the steps right:
    // the view fits the graph with them, as it does for a new step.
    it('fits again when the launchers arrive', () => {
      const launchers = launcherStates({
        scheduleCount: 0,
        webhookCount: 0,
        webhooksAvailable: false,
      });
      // The fit of a graph that has its launchers from the start.
      const withLaunchers = renderWithView({ launchers });
      const expected = viewport();
      withLaunchers.unmount();

      const { props, rerender } = renderWithView();
      const first = viewport();
      rerender(
        <UserPreferencesProvider>
          <VisualCanvas {...props} launchers={launchers} />
        </UserPreferencesProvider>
      );
      expect(first).not.toEqual(expected);
      expect(viewport()).toEqual(expected);
    });

    // A preview without editing tools fits a graph with a smaller margin.
    it('fits closer with a smaller fit padding', () => {
      const wide = renderWithView();
      const padded = viewport().zoom;
      wide.unmount();

      renderWithView({ fitPadding: 0 });

      expect(viewport().zoom).toBeGreaterThan(padded);
    });

    it('fits the view again', () => {
      const { view } = renderWithView();
      const fitted = viewport();
      act(() => view.zoomTo(2));
      expect(viewport()).not.toEqual(fitted);
      act(() => view.fitView());
      expect(viewport()).toEqual(fitted);
    });

    // parity:canvas-selection
    it('brings a step to the central zone and keeps the zoom', () => {
      const { view } = renderWithView();
      act(() => view.zoomTo(1.5));
      act(() => view.revealStep('steps[2]'));
      const { zoom } = viewport();
      expect(zoom).toBe(1.5);
      const rect = nodeScreenRect('steps[2]');
      // The free area is 72 px under the top and 48 px above the bottom;
      // the central zone is 60 percent of it.
      const areaTop = 72;
      const areaHeight = sizes.height - 72 - 48;
      expect((rect.left + rect.right) / 2).toBeGreaterThanOrEqual(
        sizes.width * 0.2 - 1e-6
      );
      expect((rect.left + rect.right) / 2).toBeLessThanOrEqual(
        sizes.width * 0.8 + 1e-6
      );
      expect((rect.top + rect.bottom) / 2).toBeGreaterThanOrEqual(
        areaTop + areaHeight * 0.2 - 1e-6
      );
      expect((rect.top + rect.bottom) / 2).toBeLessThanOrEqual(
        areaTop + areaHeight * 0.8 + 1e-6
      );
    });

    // The History tab of the Run panel lights the node of the step under the
    // pointer. The view stays where it is.
    it('spotlights one node at a time and clears it', () => {
      const { view } = renderWithView();
      const before = viewport();
      const spotlit = () =>
        graph.nodes
          .map((n) => n.key)
          .filter((key) => nodeWrapper(key).hasAttribute('data-spotlit'));

      act(() => view.highlightStep('steps[1]'));
      expect(spotlit()).toEqual(['steps[1]']);
      act(() => view.highlightStep('steps[2]'));
      expect(spotlit()).toEqual(['steps[2]']);
      act(() => view.highlightStep('no-such-step'));
      expect(spotlit()).toEqual([]);
      act(() => view.highlightStep('steps[0]'));
      act(() => view.highlightStep(null));
      expect(spotlit()).toEqual([]);
      expect(viewport()).toEqual(before);
    });

    // A reveal from outside the canvas (the Runs dock, a chip, a link) moves
    // the view only when the card is not in the central zone.
    it('does not pan to reveal a step in the central zone', () => {
      const { view } = renderWithView();
      act(() => view.zoomTo(1.5));
      act(() => view.revealStep('steps[2]'));
      const before = viewport();
      act(() => view.revealStep('steps[2]'));
      expect(viewport()).toEqual(before);
    });

    it('pans once to reveal a step that is off screen', () => {
      const { view } = renderWithView();
      act(() => view.zoomTo(2));
      const before = viewport();
      const last = graph.nodes[graph.nodes.length - 1]!.key;
      act(() => view.revealStep(last));
      const after = viewport();
      expect(after.zoom).toBe(before.zoom);
      expect(after).not.toEqual(before);
      const rect = nodeScreenRect(last);
      expect(rect.left).toBeGreaterThanOrEqual(0);
      expect(rect.right).toBeLessThanOrEqual(sizes.width);
      act(() => view.revealStep(last));
      expect(viewport()).toEqual(after);
    });

    // Screen box of a node: the viewport transform applied to its position.
    function nodeScreenRect(key: string) {
      const node = nodeWrapper(key);
      const at = /translate\((-?[\d.]+)px, (-?[\d.]+)px\)/.exec(
        node.style.transform
      )!;
      const { x, y, zoom } = viewport();
      const left = x + Number(at[1]) * zoom;
      const top = y + Number(at[2]) * zoom;
      return {
        left,
        top,
        right: left + parseFloat(node.style.width) * zoom,
        bottom: top + parseFloat(node.style.height) * zoom,
      };
    }

    // A graph that fits only where the names of its steps are under about
    // 9 px opens on its start at a readable zoom; Fit still shows it all.
    it('opens a graph that is too long at a readable zoom on its start', () => {
      sizes.width = 600;
      sizes.height = 600;
      const { view } = renderWithView();
      expect(viewport().zoom).toBeCloseTo(0.75, 5);
      const rects = graph.nodes.map((n) => nodeScreenRect(n.key));
      const start = Math.min(...rects.map((r) => r.left));
      expect(start).toBeGreaterThanOrEqual(0);
      expect(start).toBeLessThan(80);
      expect(Math.max(...rects.map((r) => r.right))).toBeGreaterThan(
        sizes.width
      );

      act(() => view.fitView());
      expect(viewport().zoom).toBeLessThan(0.7);
    });

    it('fits a graph below the toolbar, inside the side insets', () => {
      sizes.height = 600;
      renderWithView();
      const keys = graph.nodes.map((n) => n.key);
      const rects = keys.map(nodeScreenRect);
      expect(Math.min(...rects.map((r) => r.top))).toBeGreaterThanOrEqual(72);
      expect(Math.min(...rects.map((r) => r.left))).toBeGreaterThanOrEqual(24);
      expect(Math.max(...rects.map((r) => r.right))).toBeLessThanOrEqual(
        sizes.width - 24
      );
      expect(Math.max(...rects.map((r) => r.bottom))).toBeLessThanOrEqual(
        sizes.height
      );
    });

    it('keeps a graph centred in the area under the toolbar', () => {
      sizes.height = 600;
      renderWithView();
      const rects = graph.nodes.map((n) => nodeScreenRect(n.key));
      const left = Math.min(...rects.map((r) => r.left));
      const right = Math.max(...rects.map((r) => r.right));
      const top = Math.min(...rects.map((r) => r.top));
      const bottom = Math.max(...rects.map((r) => r.bottom));
      expect((left + right) / 2).toBeCloseTo(sizes.width / 2, 0);
      // The fit keeps 72 px under the toolbar and 48 px above the controls.
      expect((top + bottom) / 2).toBeCloseTo(
        72 + (sizes.height - 72 - 48) / 2,
        0
      );
    });

    // Every node is inside the canvas area.
    function expectAllInside() {
      for (const node of graph.nodes) {
        const rect = nodeScreenRect(node.key);
        expect(rect.left).toBeGreaterThanOrEqual(0);
        expect(rect.top).toBeGreaterThanOrEqual(0);
        expect(rect.right).toBeLessThanOrEqual(sizes.width);
        expect(rect.bottom).toBeLessThanOrEqual(sizes.height);
      }
    }

    describe('a new layout', () => {
      const without = (keys: string[]) => ({
        ...graph,
        nodes: graph.nodes.filter((node) => !keys.includes(node.key)),
        edges: graph.edges.filter(
          (edge) => !keys.includes(edge.source) && !keys.includes(edge.target)
        ),
      });

      // A direction change gives new positions: the view fits them again,
      // even after the user zoomed.
      it('fits again after a direction change', () => {
        sizes.height = 600;
        const { rerender, props, view } = renderWithView();
        act(() => view.zoomTo(2));
        keyHandlers().zoomIn?.();
        rerender(
          <UserPreferencesProvider>
            <VisualCanvas {...props} direction="TB" />
          </UserPreferencesProvider>
        );
        expect(viewport().zoom).toBeLessThan(2);
        expectAllInside();
      });

      // Undo, redo and discard change the steps of the graph.
      it('fits again when the steps change', () => {
        sizes.height = 600;
        const { rerender, props } = renderWithView({
          graph: without([graph.nodes[0]!.key]),
        });
        rerender(
          <UserPreferencesProvider>
            <VisualCanvas {...props} graph={graph} />
          </UserPreferencesProvider>
        );
        expectAllInside();
      });

      it('fits again after a reveal, not after a pan or zoom of the user', () => {
        sizes.height = 600;
        const smaller = without([graph.nodes[0]!.key]);
        const { rerender, props, view } = renderWithView({ graph: smaller });
        act(() => view.revealStep(smaller.nodes[0]!.key));
        const change = (next: typeof graph) =>
          rerender(
            <UserPreferencesProvider>
              <VisualCanvas {...props} graph={next} />
            </UserPreferencesProvider>
          );
        change(graph);
        expectAllInside();

        act(() => keyHandlers().zoomIn?.());
        const moved = viewport();
        change(smaller);
        expect(viewport()).toEqual(moved);
      });
    });

    describe('the toolbar of a small canvas', () => {
      afterEach(() => {
        sizes.width = 1000;
      });
      // Undo is one of these controls, at the right.
      const toolbarEnd = (
        <>
          <button type="button">Undo</button>
          <button type="button">Workflow</button>
          <button type="button">Save</button>
        </>
      );

      it('keeps its labels on a wide canvas', () => {
        sizes.width = 1200;
        renderWithView({ toolbarEnd });
        expect(screen.getByTestId('ve-toolbar')).not.toHaveAttribute(
          'data-compact'
        );
        expect(
          screen.getByRole('button', { name: 'Undo' })
        ).not.toHaveAttribute('title');
      });

      // The two toolbars of the top have one padding, so one height; a
      // separator that starts the right bar is not drawn.
      it('has the padding of the left toolbar and no leading separator', () => {
        renderWithView({ toolbarEnd });
        const bar = screen.getByTestId('ve-toolbar');
        expect(bar).toHaveClass('p-0.5');
        expect(bar).not.toHaveClass('p-1');
        expect(bar.className).toContain(
          '[&>[aria-hidden=true]:first-child]:hidden'
        );
        const left = screen.getByRole('button', { name: 'Top to bottom' })
          .parentElement as HTMLElement;
        expect(left).toHaveClass('p-0.5');
      });

      // The labels shrink to icons in a narrow bar, except the text of a
      // select (the document selector), and an overflow stays reachable.
      it('keeps the text of a select in the compact bar', () => {
        sizes.width = 1000;
        render(
          <UserPreferencesProvider>
            <CanvasOverlayInsetContext.Provider value={{ right: 600 }}>
              <VisualCanvas
                graph={graph}
                direction="LR"
                selected={null}
                frozen={false}
                readOnly={false}
                catalog={catalogSample}
                onSelect={vi.fn()}
                onEdit={vi.fn()}
                onCommand={vi.fn()}
                toolbarEnd={
                  <button type="button" role="combobox" aria-label="Document">
                    <span>doc (Parent)</span>
                    <svg />
                  </button>
                }
              />
            </CanvasOverlayInsetContext.Provider>
          </UserPreferencesProvider>
        );
        const bar = screen.getByTestId('ve-toolbar');
        expect(bar.className).toContain(
          '[&_button:has(>svg):not([role=combobox])]:text-[0px]'
        );
        expect(bar.className).not.toContain('[&_button:has(>svg)]:text-[0px]');
        expect(bar.className).toContain('justify-end-safe');
      });

      // A panel over the canvas leaves a strip: one row, icons, tooltips.
      it('goes to one row of icons when the free width is small', () => {
        sizes.width = 1000;
        render(
          <UserPreferencesProvider>
            <CanvasOverlayInsetContext.Provider value={{ right: 600 }}>
              <VisualCanvas
                graph={graph}
                direction="LR"
                selected={null}
                frozen={false}
                readOnly={false}
                catalog={catalogSample}
                onSelect={vi.fn()}
                onEdit={vi.fn()}
                onCommand={vi.fn()}
                toolbarEnd={toolbarEnd}
              />
            </CanvasOverlayInsetContext.Provider>
          </UserPreferencesProvider>
        );
        const bar = screen.getByTestId('ve-toolbar');
        expect(bar).toHaveAttribute('data-compact', 'true');
        expect(bar.className).toContain('flex-nowrap');
        expect(bar.className).not.toContain('flex-wrap');
        // Clear of the panel, and a name as tooltip on each button.
        expect(bar.parentElement?.style.right).toBe('608px');
        expect(screen.getByRole('button', { name: 'Undo' })).toHaveAttribute(
          'title',
          'Undo'
        );
        expect(screen.getByRole('button', { name: 'Save' })).toHaveAttribute(
          'title',
          'Save'
        );
        // The overview needs room: not drawn in a strip of 400 px.
        expect(screen.queryByTestId('flow-minimap')).toBeNull();
      });

      // A maximized panel covers the whole canvas: the controls of the
      // canvas go, and the controls of the host stay in the row.
      it('hides the canvas controls while a panel covers the whole canvas', () => {
        sizes.width = 1000;
        const row = document.createElement('div');
        document.body.appendChild(row);
        const view = (covered: number, hostCovers = false) => (
          <UserPreferencesProvider>
            <CanvasToolbarHostContext.Provider value={row}>
              <CanvasOverlayInsetContext.Provider
                value={{ right: covered, covered: hostCovers }}
              >
                <VisualCanvas
                  graph={graph}
                  direction="LR"
                  selected={null}
                  frozen={false}
                  readOnly={false}
                  catalog={catalogSample}
                  onSelect={vi.fn()}
                  onEdit={vi.fn()}
                  onCommand={vi.fn()}
                  toolbarStart={<button type="button">Document</button>}
                />
              </CanvasOverlayInsetContext.Provider>
            </CanvasToolbarHostContext.Provider>
          </UserPreferencesProvider>
        );
        const { rerender, unmount } = render(view(760));
        expect(
          within(row).getByRole('button', { name: 'Zoom in' })
        ).toBeInTheDocument();

        rerender(view(1000));
        expect(
          within(row).queryByRole('button', { name: 'Zoom in' })
        ).toBeNull();
        expect(
          within(row).getByRole('button', { name: 'Document' })
        ).toBeInTheDocument();

        // A maximized column beside the canvas covers it with no right inset.
        rerender(view(0, true));
        expect(
          within(row).queryByRole('button', { name: 'Zoom in' })
        ).toBeNull();

        rerender(view(760));
        expect(
          within(row).getByRole('button', { name: 'Zoom in' })
        ).toBeInTheDocument();
        unmount();
        row.remove();
      });

      // A line of notices under the toolbars covered the top of the graph.
      it('fits the graph under a notice that covers the top', () => {
        sizes.width = 1000;
        sizes.height = 600;
        render(
          <UserPreferencesProvider>
            <CanvasOverlayInsetContext.Provider value={{ right: 0, top: 200 }}>
              <VisualCanvas
                graph={graph}
                direction="TB"
                selected={null}
                frozen={false}
                readOnly={false}
                catalog={catalogSample}
                onSelect={vi.fn()}
                onEdit={vi.fn()}
                onCommand={vi.fn()}
              />
            </CanvasOverlayInsetContext.Provider>
          </UserPreferencesProvider>
        );
        const rects = graph.nodes.map((n) => nodeScreenRect(n.key));
        expect(Math.min(...rects.map((r) => r.top))).toBeGreaterThanOrEqual(
          200
        );
      });

      // A panel that opens, changes or closes never changes the zoom, once
      // the canvas has been shown for a while.
      describe('with a panel that comes and goes', () => {
        const withPanel = (right: number, top = 0) => (
          <UserPreferencesProvider>
            <CanvasOverlayInsetContext.Provider value={{ right, top }}>
              <VisualCanvas
                graph={graph}
                direction="TB"
                selected={null}
                frozen={false}
                readOnly={false}
                catalog={catalogSample}
                onSelect={vi.fn()}
                onEdit={vi.fn()}
                onCommand={vi.fn()}
              />
            </CanvasOverlayInsetContext.Provider>
          </UserPreferencesProvider>
        );
        // The zoom that a fit gives with this panel from the start.
        function fittedZoom(right: number) {
          const first = render(withPanel(right));
          const { zoom } = viewport();
          first.unmount();
          return zoom;
        }

        beforeEach(() => {
          vi.useFakeTimers();
          // The graph is narrow: only the panel of 700 px leaves it too
          // little width for the zoom of the fit with no panel.
          sizes.width = 1000;
          sizes.height = 900;
        });
        afterEach(() => vi.useRealTimers());

        it('keeps the zoom when a panel opens and closes', () => {
          const { rerender } = render(withPanel(0));
          const { zoom } = viewport();
          act(() => vi.advanceTimersByTime(AUTO_FIT_SETTLE_MS + 1));
          rerender(withPanel(700));
          expect(viewport().zoom).toBe(zoom);
          rerender(withPanel(0));
          expect(viewport().zoom).toBe(zoom);
        });

        // The fit of each later room has a larger zoom than the first one:
        // the view never takes it, and only pans.
        it('keeps the zoom when a panel gives its place to another one', () => {
          const first = fittedZoom(700);
          expect(first).toBeLessThan(fittedZoom(500));
          const { rerender } = render(withPanel(700));
          act(() => vi.advanceTimersByTime(AUTO_FIT_SETTLE_MS + 1));
          rerender(withPanel(500));
          expect(viewport().zoom).toBe(first);
          rerender(withPanel(700));
          rerender(withPanel(300));
          expect(viewport().zoom).toBe(first);
        });

        // The first fit, with the panel open, is the zoom of the page.
        it('keeps the zoom of the first fit when the panel closes', () => {
          const first = fittedZoom(700);
          expect(first).toBeLessThan(fittedZoom(0));
          const { rerender } = render(withPanel(700));
          act(() => vi.advanceTimersByTime(AUTO_FIT_SETTLE_MS + 1));
          rerender(withPanel(0));
          expect(viewport().zoom).toBe(first);
        });

        it('gives the graph its place back when the zoom holds', () => {
          const { rerender } = render(withPanel(0));
          const before = viewport();
          act(() => vi.advanceTimersByTime(AUTO_FIT_SETTLE_MS + 1));
          rerender(withPanel(700));
          rerender(withPanel(0));
          expect(viewport()).toEqual(before);
        });

        // The fit of the room without the panel has a larger zoom: the view
        // keeps its zoom, and the graph takes the middle of that room.
        it('centres the graph in the room that a closed panel gives back', () => {
          const middle = () => {
            const rects = graph.nodes.map((n) => nodeScreenRect(n.key));
            return (
              (Math.min(...rects.map((r) => r.left)) +
                Math.max(...rects.map((r) => r.right))) /
              2
            );
          };
          const open = render(withPanel(0));
          const fitted = middle();
          open.unmount();
          const first = fittedZoom(700);
          const { rerender } = render(withPanel(700));
          expect(middle()).toBeLessThan(fitted - 100);
          act(() => vi.advanceTimersByTime(AUTO_FIT_SETTLE_MS + 1));
          rerender(withPanel(0));
          expect(viewport().zoom).toBe(first);
          expect(middle()).toBeCloseTo(fitted, 1);
        });

        // A notice that grows over an empty part of the canvas does not move
        // the graph.
        it('keeps the graph in place under a notice that leaves it in view', () => {
          const { rerender } = render(withPanel(0));
          const before = viewport();
          const rects = graph.nodes.map((n) => nodeScreenRect(n.key));
          // The notice ends above the graph, and below the toolbar inset.
          const top = Math.floor(Math.min(...rects.map((r) => r.top))) - 40;
          expect(top).toBeGreaterThan(72);
          act(() => vi.advanceTimersByTime(AUTO_FIT_SETTLE_MS + 1));
          rerender(withPanel(0, top));
          expect(viewport()).toEqual(before);
        });
      });

      // The fit keeps its content clear of the panel.
      it('fits the graph in the part that the panel leaves free', () => {
        sizes.width = 1000;
        sizes.height = 600;
        render(
          <UserPreferencesProvider>
            <CanvasOverlayInsetContext.Provider value={{ right: 500 }}>
              <VisualCanvas
                graph={graph}
                direction="TB"
                selected={null}
                frozen={false}
                readOnly={false}
                catalog={catalogSample}
                onSelect={vi.fn()}
                onEdit={vi.fn()}
                onCommand={vi.fn()}
              />
            </CanvasOverlayInsetContext.Provider>
          </UserPreferencesProvider>
        );
        const rects = graph.nodes.map((n) => nodeScreenRect(n.key));
        expect(Math.max(...rects.map((r) => r.right))).toBeLessThanOrEqual(
          1000 - 500 - 24
        );
      });
    });

    // A reveal never changes the zoom, even a tiny one.
    it('keeps a tiny zoom when it reveals a step', () => {
      const { view } = renderWithView();
      act(() => view.zoomTo(0.1));
      act(() => view.revealStep('steps[2]'));
      expect(viewport().zoom).toBe(0.1);
    });

    describe('an agent graph', () => {
      afterEach(() => {
        sizes.width = 1000;
        sizes.height = 400;
      });
      const tools = (count: number) =>
        Array.from({ length: count }, (_, i) =>
          makeStep({ key: `steps[${i}]`, explicitName: `tool ${i + 1}` })
        );
      const agentGraph = (count: number) => {
        const model = makeModel(tools(count), {
          dagType: 'agent',
          text: 'type: agent\nllm:\n  provider: p\n  model: m\n',
        });
        return buildCanvasGraph({
          model,
          names: makeNames(model),
          issues: { byStep: {}, dag: [] },
        });
      };
      const columnsOf = () => {
        const xs = new Set(
          Array.from(
            document.querySelectorAll<HTMLElement>('[data-shape="tool"]')
          ).map(
            (card) =>
              /translate\((-?[\d.]+)px/.exec(
                card.closest<HTMLElement>('[data-flow-node]')!.style.transform
              )![1]
          )
        );
        return xs.size;
      };

      it('fits 100 tools at a readable zoom and shows the top', () => {
        sizes.height = 600;
        renderWithView({ graph: agentGraph(100), direction: 'TB' });
        // The whole grid would need about 0.3 at this size.
        expect(viewport().zoom).toBeGreaterThanOrEqual(0.5);
        expect(viewport().y).toBe(72);
      });

      // The top of the hub is below the 56 px toolbar, after the first fit
      // and after the fit button.
      it('fits the hub below the toolbar', () => {
        sizes.height = 600;
        renderWithView({ graph: agentGraph(100), direction: 'TB' });
        const hubTop = () => nodeScreenRect('agent').top;
        expect(hubTop()).toBeGreaterThanOrEqual(56 + 16);
        fireEvent.wheel(screen.getByTestId('ve-canvas'), { deltaY: 300 });
        fireEvent.click(screen.getByRole('button', { name: 'Fit view' }));
        expect(hubTop()).toBeGreaterThanOrEqual(56 + 16);
      });

      // The filter brings a match into view, and Enter goes to the next.
      it('pans to the first match of the filter and steps with Enter', () => {
        sizes.height = 600;
        renderWithView({ graph: agentGraph(100), direction: 'TB' });
        const inside = (key: string) => {
          const rect = nodeScreenRect(key);
          return (
            rect.bottom > 0 &&
            rect.top < sizes.height &&
            rect.right > 0 &&
            rect.left < sizes.width
          );
        };
        expect(inside('steps[69]')).toBe(false);
        const box = screen.getByRole('searchbox', {
          name: 'Filter tools by name',
        });
        fireEvent.change(box, { target: { value: 'tool 70' } });
        expect(inside('steps[69]')).toBe(true);

        fireEvent.change(box, { target: { value: 'tool 7' } });
        expect(inside('steps[6]')).toBe(true);
        fireEvent.keyDown(box, { key: 'Enter' });
        expect(inside('steps[69]')).toBe(true);
        fireEvent.keyDown(box, { key: 'Enter', shiftKey: true });
        expect(inside('steps[6]')).toBe(true);
      });

      it('fits a short agent below the toolbar too', () => {
        sizes.height = 900;
        renderWithView({ graph: agentGraph(3), direction: 'TB' });
        expect(nodeScreenRect('agent').top).toBeGreaterThanOrEqual(72);
      });

      it('chooses the columns from the width of the canvas', () => {
        sizes.width = 1000;
        const narrow = renderWithView({
          graph: agentGraph(30),
          direction: 'TB',
        });
        expect(columnsOf()).toBe(agentColumns(1000));
        narrow.unmount();
        sizes.width = 1900;
        renderWithView({ graph: agentGraph(30), direction: 'TB' });
        expect(columnsOf()).toBe(agentColumns(1900));
        expect(agentColumns(1900)).toBeGreaterThan(agentColumns(1000));
      });

      it('moves the selection through the grid with the arrow keys', () => {
        sizes.width = 1000;
        const { props } = renderWithView({
          graph: agentGraph(10),
          direction: 'TB',
          selected: 'steps[1]',
        });
        act(() => keyHandlers().navRight?.());
        expect(props.onSelect).toHaveBeenLastCalledWith('steps[2]');
        act(() => keyHandlers().navDown?.());
        // 4 columns at 1000 px.
        expect(props.onSelect).toHaveBeenLastCalledWith('steps[5]');
        act(() => keyHandlers().navUp?.());
        expect(props.onSelect).toHaveBeenLastCalledWith('agent');
      });

      it('has a filter box on the toolbar for an agent only', () => {
        const agent = renderWithView({ graph: agentGraph(3) });
        expect(screen.getByRole('searchbox')).toBeInTheDocument();
        agent.unmount();
        renderWithView();
        expect(screen.queryByRole('searchbox')).toBeNull();
      });
    });

    // The wheel moves a graph of any kind; Ctrl or Cmd zooms.
    it('pans a classic graph with the wheel and zooms with Ctrl', async () => {
      renderWithView();
      const flow = screen.getByTestId('flow');
      // The wheel events of one frame change the view at the next frame.
      const frame = () =>
        act(async () => {
          await new Promise<void>((resolve) =>
            requestAnimationFrame(() => resolve())
          );
        });
      const before = viewport();
      fireEvent.wheel(flow, { deltaY: 120 });
      await frame();
      const panned = viewport();
      expect(panned.zoom).toBe(before.zoom);
      expect(panned.y).not.toBe(before.y);
      fireEvent.wheel(flow, { deltaY: -120, ctrlKey: true });
      await frame();
      expect(viewport().zoom).toBeGreaterThan(before.zoom);
    });

    describe('a long graph', () => {
      let observers: ((entries: unknown[]) => void)[] = [];
      beforeEach(() => {
        observers = [];
        vi.stubGlobal(
          'ResizeObserver',
          class {
            constructor(callback: (entries: unknown[]) => void) {
              observers.push(callback);
            }
            observe() {}
            unobserve() {}
            disconnect() {}
          }
        );
      });
      afterEach(() => {
        vi.unstubAllGlobals();
        vi.useRealTimers();
        sizes.width = 1000;
        sizes.height = 400;
      });
      const longGraph = (count: number) => {
        const model = makeModel(
          Array.from({ length: count }, (_, i) =>
            makeStep({
              key: `steps[${i}]`,
              explicitName: `s${i}`,
              depends: i === 0 ? [] : [`s${i - 1}`],
            })
          )
        );
        return buildCanvasGraph({
          model,
          names: makeNames(model),
          issues: { byStep: {}, dag: [] },
        });
      };
      // The size changes as a layout change does: the observers report it.
      const resize = (width: number, height: number) => {
        sizes.width = width;
        sizes.height = height;
        act(() => {
          observers.forEach((callback) =>
            callback([{ contentRect: { width, height } }])
          );
        });
      };
      // Ends the first moments of the canvas, in which a resize fits again.
      const settleCanvas = () => {
        act(() => {
          vi.advanceTimersByTime(AUTO_FIT_SETTLE_MS + 1);
        });
      };
      const graphBox = () => {
        const rects = graph.nodes.map((n) => nodeScreenRect(n.key));
        return {
          top: Math.min(...rects.map((r) => r.top)),
          bottom: Math.max(...rects.map((r) => r.bottom)),
        };
      };
      const inFreeArea = (key: string) => {
        const rect = nodeScreenRect(key);
        expect(rect.top).toBeGreaterThanOrEqual(72);
        expect(rect.bottom).toBeLessThanOrEqual(sizes.height - 48);
        expect(rect.left).toBeGreaterThanOrEqual(24);
        expect(rect.right).toBeLessThanOrEqual(sizes.width - 24);
      };

      // The keys move the selection: the view follows it, at the same zoom.
      it('brings the step of an arrow key into the free area', () => {
        sizes.height = 600;
        const long = longGraph(40);
        const neighbour = vi.mocked(neighbourStep);
        neighbour.mockReturnValueOnce('steps[30]');
        renderWithView({ graph: long, direction: 'TB', selected: 'steps[0]' });
        const zoom = viewport().zoom;
        act(() => keyHandlers().navDown?.());
        expect(viewport().zoom).toBe(zoom);
        inFreeArea('steps[30]');
      });

      it('does not move the view for a step that is already visible', () => {
        sizes.height = 600;
        const neighbour = vi.mocked(neighbourStep);
        neighbour.mockReturnValueOnce('steps[1]');
        renderWithView({
          graph: longGraph(40),
          direction: 'TB',
          selected: 'steps[0]',
        });
        const before = viewport();
        act(() => keyHandlers().navDown?.());
        expect(viewport()).toEqual(before);
      });

      // The dock opens when a step is selected: the canvas gets shorter and
      // the selected node must stay in the part that shows.
      it('keeps the selected step in view when the canvas gets shorter', () => {
        vi.useFakeTimers();
        sizes.height = 900;
        renderWithView({
          graph: longGraph(40),
          direction: 'TB',
          selected: 'steps[8]',
        });
        // The first report of an observer is the initial size.
        resize(1000, 900);
        resize(1000, 450);
        act(() => {
          vi.advanceTimersByTime(300);
        });
        inFreeArea('steps[8]');
      });

      // A dock that opens under the canvas takes its height. With no step
      // selected, the graph moves up only as far as the dock would cut it,
      // and goes back to its fit when the dock closes. The zoom stays.
      it('keeps the graph clear of a dock that opens, at the same zoom', () => {
        vi.useFakeTimers();
        sizes.height = 900;
        renderWithView({ direction: 'TB' });
        resize(1000, 900);
        settleCanvas();
        const before = viewport();
        const box = graphBox();
        // Room for the graph between the insets (72 px and 48 px), but not
        // at its place.
        const height = Math.ceil(box.bottom - box.top) + 72 + 48 + 16;
        expect(box.bottom).toBeGreaterThan(height - 48);
        resize(1000, height);
        act(() => {
          vi.advanceTimersByTime(300);
        });
        const after = viewport();
        expect(after.zoom).toBe(before.zoom);
        expect(after.x).toBe(before.x);
        expect(graphBox().top).toBeGreaterThanOrEqual(72);
        expect(graphBox().bottom).toBeLessThanOrEqual(height - 48 + 0.5);

        resize(1000, 900);
        act(() => {
          vi.advanceTimersByTime(300);
        });
        expect(viewport()).toEqual(before);
      });

      it('keeps the graph in place when a dock leaves it in view', () => {
        vi.useFakeTimers();
        sizes.height = 900;
        renderWithView({ direction: 'TB' });
        resize(1000, 900);
        settleCanvas();
        const before = viewport();
        // The graph ends 8 px above the bottom inset of 48 px.
        resize(1000, Math.ceil(graphBox().bottom) + 8 + 48);
        act(() => {
          vi.advanceTimersByTime(300);
        });
        expect(viewport()).toEqual(before);
      });

      // A panel that shrinks the canvas moves the graph only if it must: a
      // graph that stays in the free area keeps its place and its zoom.
      it('keeps the graph in place when a panel leaves it in view', () => {
        vi.useFakeTimers();
        sizes.width = 1000;
        sizes.height = 600;
        renderWithView({ direction: 'TB' });
        resize(1000, 600);
        settleCanvas();
        const before = viewport();
        const rects = graph.nodes.map((n) => nodeScreenRect(n.key));
        const right = Math.max(...rects.map((r) => r.right));
        // The panel leaves the whole graph in view.
        resize(Math.ceil(right) + 24, 600);
        act(() => {
          vi.advanceTimersByTime(300);
        });
        expect(viewport()).toEqual(before);
      });

      it('pans the graph, and keeps its zoom, when a panel would cover it', () => {
        vi.useFakeTimers();
        sizes.width = 1000;
        sizes.height = 600;
        renderWithView({ direction: 'TB' });
        resize(1000, 600);
        settleCanvas();
        const before = viewport();
        const rects = graph.nodes.map((n) => nodeScreenRect(n.key));
        const width =
          Math.max(...rects.map((r) => r.right)) -
          Math.min(...rects.map((r) => r.left));
        // The canvas keeps room for the graph, but not at its place. It
        // stays wide enough for the toolbar on one row: the top inset, and
        // so the place of the graph in height, do not change.
        const shrunk = 560;
        expect(width).toBeLessThanOrEqual(shrunk - 48);
        resize(shrunk, 600);
        act(() => {
          vi.advanceTimersByTime(300);
        });
        const after = viewport();
        expect(after.zoom).toBe(before.zoom);
        expect(after.x).toBeLessThan(before.x);
        expect(after.y).toBe(before.y);
        const moved = graph.nodes.map((n) => nodeScreenRect(n.key));
        expect(Math.max(...moved.map((r) => r.right))).toBeLessThanOrEqual(
          shrunk - 24 + 0.5
        );
        expect(Math.min(...moved.map((r) => r.left))).toBeGreaterThanOrEqual(
          24
        );
      });

      // A graph that no longer fits in width keeps its zoom: only the pan
      // moves it, and its start side stays in view.
      it('keeps the zoom, and the start side, when a panel leaves too little width', () => {
        vi.useFakeTimers();
        sizes.width = 1000;
        sizes.height = 600;
        renderWithView({ direction: 'TB' });
        resize(1000, 600);
        settleCanvas();
        const before = viewport();
        const rects = graph.nodes.map((n) => nodeScreenRect(n.key));
        const width =
          Math.max(...rects.map((r) => r.right)) -
          Math.min(...rects.map((r) => r.left));
        resize(Math.round(width * 0.7 + 48), 600);
        act(() => {
          vi.advanceTimersByTime(300);
        });
        expect(viewport().zoom).toBe(before.zoom);
        const moved = graph.nodes.map((n) => nodeScreenRect(n.key));
        expect(Math.min(...moved.map((r) => r.left))).toBeGreaterThanOrEqual(
          24 - 0.5
        );
      });

      // A reveal asked while the canvas is hidden waits for the size.
      it('applies a reveal that came before the canvas had a size', () => {
        sizes.width = 0;
        sizes.height = 0;
        const { view } = renderWithView({
          graph: longGraph(40),
          direction: 'TB',
        });
        act(() => view.revealStep('steps[25]'));
        resize(1000, 600);
        inFreeArea('steps[25]');
      });

      it('applies a reveal again to the final size of the canvas', () => {
        sizes.height = 900;
        const { view } = renderWithView({
          graph: longGraph(40),
          direction: 'TB',
        });
        act(() => view.revealStep('steps[25]'));
        resize(1000, 450);
        inFreeArea('steps[25]');
      });

      it('stops waiting for a size after a pan of the user', () => {
        sizes.height = 900;
        const { view } = renderWithView({
          graph: longGraph(40),
          direction: 'TB',
        });
        act(() => view.revealStep('steps[25]'));
        fireEvent.wheel(screen.getByTestId('flow'), { deltaY: 40 });
        const panned = viewport();
        resize(1000, 450);
        expect(viewport()).toEqual(panned);
      });
    });

    it('zooms in, out and back to 100% with the zoom keys', () => {
      const { view } = renderWithView();
      act(() => keyHandlers().zoomReset?.());
      expect(view.getZoom()).toBe(1);
      act(() => keyHandlers().zoomIn?.());
      expect(view.getZoom()).toBeGreaterThan(1);
      act(() => keyHandlers().zoomReset?.());
      act(() => keyHandlers().zoomOut?.());
      expect(view.getZoom()).toBeLessThan(1);
    });

    it('does not move for an unknown step', () => {
      const { view } = renderWithView();
      const before = viewport();
      act(() => view.revealStep('steps[99]'));
      expect(viewport()).toEqual(before);
    });
  });
});

describe('the top-left toolbar and the display options', () => {
  afterEach(() => {
    window.localStorage.clear();
  });

  // The zoom buttons and the export button sit beside the direction arrows;
  // the right toolbar and the old corners no longer have them.
  it('has the zoom, export and display buttons beside the arrows', () => {
    renderCanvas();
    const left = screen.getByRole('button', { name: 'Top to bottom' })
      .parentElement as HTMLElement;
    for (const name of [
      'Left to right',
      'Zoom in',
      'Zoom out',
      'Fit view',
      'Export graph',
    ]) {
      expect(within(left).getByRole('button', { name })).toBeInTheDocument();
    }
    expect(
      within(left).getByRole('button', { name: 'Simplified view' })
    ).toHaveAttribute('aria-pressed', 'false');
    expect(within(left).getByTestId('flow-zoom-reset')).toBeInTheDocument();
    const right = screen.queryByTestId('ve-toolbar');
    if (right) {
      expect(
        within(right).queryByRole('button', { name: 'Export graph' })
      ).toBeNull();
    }
  });

  it('shows only the icons of the steps when Simplified view is pressed', async () => {
    renderCanvas();
    const first = graph.nodes[0]!;
    expect(within(nodeCard(first.key)).getByText(first.label)).toBeVisible();
    const before = nodeWrapper(first.key).style.width;
    await userEvent.click(
      screen.getByRole('button', { name: 'Simplified view' })
    );
    expect(within(nodeCard(first.key)).queryByText(first.label)).toBeNull();
    expect(nodeCard(first.key)).toHaveAttribute('aria-label', first.label);
    expect(nodeWrapper(first.key).style.width).toBe('56px');
    expect(before).toBe('240px');
    expect(window.localStorage.getItem('dagu.canvas.details')).toBe('0');
  });
});

describe('VisualCanvas launchers', () => {
  const launchers = launcherStates({
    scheduleCount: 0,
    webhookCount: 1,
    webhooksAvailable: true,
  });

  it('draws a node for each launcher next to the step cards', () => {
    renderCanvas({ launchers });
    expect(screen.getByTestId('ve-launcher-manual')).toHaveAttribute(
      'data-status',
      'active'
    );
    // Neither Cron nor Always on is set up: one dashed placeholder.
    expect(screen.getByTestId('ve-launcher-schedule')).toHaveAttribute(
      'data-status',
      'dashed'
    );
    expect(screen.getByTestId('ve-launcher-webhook')).toHaveAttribute(
      'data-status',
      'active'
    );
    expect(screen.queryByTestId('ve-launcher-cron')).toBeNull();
    expect(screen.queryByTestId('ve-launcher-always')).toBeNull();
    for (const node of graph.nodes) {
      expect(nodeCard(node.key)).toBeInTheDocument();
    }
  });

  it('draws no Webhook node when the instance has no webhooks', () => {
    renderCanvas({
      launchers: launcherStates({
        scheduleCount: 1,
        webhookCount: null,
        webhooksAvailable: false,
      }),
    });
    expect(screen.queryByTestId('ve-launcher-webhook')).toBeNull();
    expect(screen.getByTestId('ve-launcher-cron')).toHaveAttribute(
      'data-status',
      'active'
    );
  });

  it('draws nothing without launchers', () => {
    renderCanvas();
    expect(screen.queryByTestId('ve-launcher-manual')).toBeNull();
  });

  it('opens a launcher on click and selects no step', () => {
    const onLauncher = vi.fn();
    const { props } = renderCanvas({ launchers, onLauncher });
    fireEvent.click(
      within(screen.getByTestId('ve-launcher-schedule')).getByRole('button')
    );
    expect(onLauncher).toHaveBeenCalledWith('schedule');
    expect(props.onSelect).not.toHaveBeenCalled();
  });

  it('opens no inspector on a double click of a launcher', () => {
    const { props } = renderCanvas({ launchers, onLauncher: vi.fn() });
    fireEvent.doubleClick(screen.getByTestId('ve-launcher-manual'));
    expect(props.onCommand).not.toHaveBeenCalled();
  });

  // Always on stands for `restart_policy` and takes the place of Cron: the
  // two exclude each other (spec 080).
  describe('Always on', () => {
    const withPolicy = (
      restartPolicy: 'no' | 'always' | 'unless-stopped',
      restartWaitSec: number | null = null,
      restartRetentionRuns: number | null = null,
      restartRetentionDays: number | null = null
    ) =>
      launcherStates({
        scheduleCount: 0,
        restartPolicy,
        restartWaitSec,
        restartRetentionRuns,
        restartRetentionDays,
        webhookCount: 0,
        webhooksAvailable: true,
      });
    const button = (id: string) =>
      within(screen.getByTestId(`ve-launcher-${id}`)).getByRole('button');
    const summary = () => screen.queryByTestId('ve-launcher-summary');

    // The slot of Cron and Always on has one placeholder: the name of both
    // choices, and no second line.
    it('draws one dashed placeholder for both choices without a policy', () => {
      renderCanvas({ launchers: withPolicy('no') });
      expect(screen.getByTestId('ve-launcher-schedule')).toHaveAttribute(
        'data-status',
        'dashed'
      );
      expect(button('schedule')).toHaveAttribute(
        'aria-label',
        'Cron or Always on: Not set up. Choose a cron schedule or Always on.'
      );
      expect(button('schedule')).toHaveTextContent(/^Cron or Always on$/);
      expect(summary()).toBeNull();
      expect(screen.queryByTestId('ve-launcher-cron')).toBeNull();
      expect(screen.queryByTestId('ve-launcher-always')).toBeNull();
    });

    it('draws a solid card in place of Cron, with its wait', () => {
      renderCanvas({ launchers: withPolicy('always', 5, 20) });
      expect(screen.getByTestId('ve-launcher-always')).toHaveAttribute(
        'data-status',
        'active'
      );
      expect(screen.queryByTestId('ve-launcher-cron')).toBeNull();
      expect(summary()).toHaveTextContent(/^Wait 5 s$/);
      // One line, cut with an ellipsis when it is longer than the card.
      expect(summary()).toHaveClass('truncate');
      // As wide as the other launchers: LAUNCHER_WIDTH, 176 px.
      expect(button('always')).toHaveClass('w-44');
      expect(button('always')).toHaveTextContent(/^Always onWait 5 s$/);
      // The runs kept are in the tooltip only.
      expect(button('always')).toHaveAttribute(
        'title',
        'Always on: Restarts after each run, wait 5 s, keeps 20 runs'
      );
    });

    it('tells the runs kept by default in the tooltip', () => {
      renderCanvas({ launchers: withPolicy('always', 5) });
      expect(button('always')).toHaveAttribute(
        'aria-label',
        'Always on: Restarts after each run, wait 5 s, keeps 100 runs, or as many as the base configuration sets'
      );
    });

    it('tells the days kept in the tooltip', () => {
      renderCanvas({ launchers: withPolicy('always', 5, null, 7) });
      expect(summary()).toHaveTextContent(/^Wait 5 s$/);
      expect(button('always')).toHaveAttribute(
        'title',
        'Always on: Restarts after each run, wait 5 s, keeps runs for 7 days'
      );
    });

    it('uses the singular for one day kept', () => {
      renderCanvas({ launchers: withPolicy('unless-stopped', null, null, 1) });
      expect(button('always')).toHaveAttribute(
        'title',
        'Always on: Restarts unless stopped, keeps runs for 1 day'
      );
    });

    it('draws no second line for Always without a wait', () => {
      renderCanvas({ launchers: withPolicy('always', null, 20) });
      expect(summary()).toBeNull();
    });

    it('tells Unless stopped without a wait', () => {
      renderCanvas({ launchers: withPolicy('unless-stopped') });
      expect(summary()).toHaveTextContent(/^Unless stopped$/);
      expect(button('always')).toHaveAttribute(
        'aria-label',
        'Always on: Restarts unless stopped, keeps 100 runs, or as many as the base configuration sets'
      );
    });

    it('tells Unless stopped with its wait', () => {
      renderCanvas({ launchers: withPolicy('unless-stopped', 5, 20) });
      expect(summary()).toHaveTextContent(/^Unless stopped, wait 5 s$/);
    });

    it('opens the Always on panel on click', () => {
      const onLauncher = vi.fn();
      renderCanvas({ launchers: withPolicy('always', 5), onLauncher });
      fireEvent.click(button('always'));
      expect(onLauncher).toHaveBeenCalledWith('always');
    });

    it('keeps the name and the state in the simplified view, with no second line', () => {
      window.localStorage.setItem(CANVAS_DETAILS_KEY, '0');
      try {
        renderCanvas({ launchers: withPolicy('always', 5, 20) });
        expect(button('always')).toHaveTextContent('');
        expect(summary()).toBeNull();
        expect(button('always')).toHaveAttribute(
          'aria-label',
          'Always on: Restarts after each run, wait 5 s, keeps 20 runs'
        );
      } finally {
        window.localStorage.removeItem(CANVAS_DETAILS_KEY);
      }
    });
  });

  // While its workflow is alive, a solid Always on card takes the colours of
  // a running step during a run, and counts down the wait before the next.
  describe('Always on state', () => {
    const states = (restartPolicy: 'no' | 'always') =>
      launcherStates({
        scheduleCount: 0,
        restartPolicy,
        restartWaitSec: 5,
        webhookCount: 0,
        webhooksAvailable: true,
      });
    const card = () => screen.getByTestId('ve-launcher-always');
    const always = () => within(card()).getByRole('button');
    const summary = () => screen.queryByTestId('ve-launcher-summary');
    const running = statusCardClass(NodeStatus.Running).split(' ');
    const text =
      'Always on: Restarts after each run, wait 5 s, keeps 100 runs, or as many as the base configuration sets';

    it('takes the colours of a running step during a run, and says so', () => {
      renderCanvas({
        launchers: states('always'),
        launcherAlive: { phase: 'running' },
      });
      expect(card()).toHaveAttribute('data-alive', 'running');
      expect(always()).toHaveClass(...running);
      expect(summary()).toHaveTextContent(/^Wait 5 s$/);
      expect(always()).toHaveAttribute('title', `${text}, running`);
      expect(always()).toHaveAttribute('aria-label', `${text}, running`);
    });

    // 2.5 s left reads as 3 s.
    it('counts down the wait before the next run', () => {
      renderCanvas({
        launchers: states('always'),
        launcherAlive: { phase: 'waiting', nextRunAt: Date.now() + 2500 },
      });
      expect(summary()).toHaveTextContent(/^Next run in 3 s$/);
      expect(always()).toHaveAttribute('title', `${text}, next run in 3 s`);
      expect(always()).not.toHaveClass(...running);
    });

    it('tells that the next run starts once the wait is over', () => {
      renderCanvas({
        launchers: states('always'),
        launcherAlive: { phase: 'starting' },
      });
      expect(summary()).toHaveTextContent(/^Starting$/);
      expect(always()).toHaveAttribute('title', `${text}, starting`);
    });

    it('draws the plain card while the workflow is not alive', () => {
      renderCanvas({ launchers: states('always'), launcherAlive: null });
      expect(card()).not.toHaveAttribute('data-alive');
      expect(always()).not.toHaveClass(...running);
      expect(summary()).toHaveTextContent(/^Wait 5 s$/);
      expect(always()).toHaveAttribute('title', text);
    });

    it('tells nothing on the placeholder, Manual and Webhook', () => {
      renderCanvas({
        launchers: states('no'),
        launcherAlive: { phase: 'running' },
      });
      for (const id of ['schedule', 'manual', 'webhook']) {
        expect(screen.getByTestId(`ve-launcher-${id}`)).not.toHaveAttribute(
          'data-alive'
        );
      }
    });

    it('keeps the state in words on the tile of the simplified view', () => {
      window.localStorage.setItem(CANVAS_DETAILS_KEY, '0');
      try {
        renderCanvas({
          launchers: states('always'),
          launcherAlive: { phase: 'waiting', nextRunAt: Date.now() + 2500 },
        });
        expect(summary()).toBeNull();
        expect(always()).toHaveAttribute(
          'aria-label',
          `${text}, next run in 3 s`
        );
      } finally {
        window.localStorage.removeItem(CANVAS_DETAILS_KEY);
      }
    });
  });

  // The owner asked to see how many cron expressions are set up.
  describe('count of cron expressions', () => {
    const withSchedules = (scheduleCount: number) =>
      launcherStates({
        scheduleCount,
        webhookCount: 0,
        webhooksAvailable: true,
      });
    const cronButton = () =>
      within(screen.getByTestId('ve-launcher-cron')).getByRole('button');

    it('shows the number as a badge and names it on the node', () => {
      renderCanvas({ launchers: withSchedules(2) });
      expect(screen.getByTestId('ve-launcher-count')).toHaveTextContent('2');
      expect(cronButton()).toHaveAttribute(
        'aria-label',
        'Cron, 2 schedules: Scheduled'
      );
      expect(cronButton()).toHaveAttribute(
        'title',
        'Cron, 2 schedules: Scheduled'
      );
    });

    it('uses the singular for one schedule', () => {
      renderCanvas({ launchers: withSchedules(1) });
      expect(screen.getByTestId('ve-launcher-count')).toHaveTextContent('1');
      expect(cronButton()).toHaveAttribute(
        'aria-label',
        'Cron, 1 schedule: Scheduled'
      );
    });

    it('draws no badge on the placeholder when there is no schedule', () => {
      renderCanvas({ launchers: withSchedules(0) });
      expect(screen.queryByTestId('ve-launcher-count')).toBeNull();
      expect(screen.queryByTestId('ve-launcher-cron')).toBeNull();
    });

    it('keeps the badge in the simplified view', () => {
      window.localStorage.setItem(CANVAS_DETAILS_KEY, '0');
      try {
        renderCanvas({ launchers: withSchedules(3) });
        expect(screen.getByTestId('ve-launcher-count')).toHaveTextContent('3');
        expect(cronButton()).toHaveAttribute(
          'aria-label',
          'Cron, 3 schedules: Scheduled'
        );
      } finally {
        window.localStorage.removeItem(CANVAS_DETAILS_KEY);
      }
    });

    // The owner asked for the name alone: no second line, except on a solid
    // Always on card.
    it('shows only the name on Cron, Manual and Webhook, without a subtitle', () => {
      renderCanvas({ launchers: withSchedules(2) });
      const button = (id: string) =>
        within(screen.getByTestId(`ve-launcher-${id}`)).getByRole('button');
      expect(button('manual')).toHaveTextContent(/^Manual$/);
      expect(button('webhook')).toHaveTextContent(/^Webhook$/);
      // The count badge is the only other text of the Cron card.
      expect(button('cron')).toHaveTextContent(/^Cron2$/);
      for (const id of ['manual', 'cron', 'webhook']) {
        expect(button(id)).not.toHaveTextContent(
          /Available|Not set up|Scheduled|Enabled/
        );
      }
      // The state stays in the accessible name and the tooltip.
      expect(button('manual')).toHaveAttribute(
        'aria-label',
        'Manual: Available'
      );
      expect(button('manual')).toHaveAttribute('title', 'Manual: Available');
      expect(button('webhook')).toHaveAttribute(
        'aria-label',
        'Webhook: Not set up'
      );
    });

    it('draws the cron count with the shared count badge', () => {
      renderCanvas({ launchers: withSchedules(2) });
      expect(screen.getByTestId('ve-launcher-count')).toHaveClass(
        'h-5',
        'min-w-5',
        'rounded-full',
        'bg-primary',
        'absolute'
      );
    });

    it('shows no badge on Manual and Webhook', () => {
      renderCanvas({ launchers: withSchedules(2) });
      expect(
        within(screen.getByTestId('ve-launcher-manual')).queryByTestId(
          've-launcher-count'
        )
      ).toBeNull();
      expect(
        within(screen.getByTestId('ve-launcher-webhook')).queryByTestId(
          've-launcher-count'
        )
      ).toBeNull();
    });
  });

  // The owner asked that a dashed node and its edges stay dashed when the node
  // is focused or open, with the same dashes for the border and the edges.
  describe('dashes of a launcher that is not set up', () => {
    const outline = () =>
      within(screen.getByTestId('ve-launcher-schedule')).getByTestId(
        've-launcher-outline'
      );
    const rect = () => outline().querySelector('rect')!;

    it('draws the border as dashes of the same pattern as the edges', () => {
      renderCanvas({ launchers });
      expect(rect().getAttribute('stroke-dasharray')).toBe('6 4');
      // The edges of one launcher share their line to the trunk: only the
      // first of them draws it.
      const edges = screen
        .getAllByTestId('ve-launcher-edge')
        .filter((edge) => edge.getAttribute('data-status') === 'dashed')
        .filter((edge) => edge.querySelector('path[data-flow-edge-path]'));
      expect(edges.length).toBeGreaterThan(0);
      for (const edge of edges) {
        expect(
          edge.querySelector<SVGPathElement>('path[data-flow-edge-path]')!.style
            .strokeDasharray
        ).toBe('6 4');
      }
    });

    it('keeps the dashes of the border and of the edges when the node is open', () => {
      renderCanvas({ launchers, activeLauncher: 'schedule' });
      expect(rect().getAttribute('stroke-dasharray')).toBe('6 4');
      expect(rect().getAttribute('class')).toContain('stroke-primary');
      // No solid ring over the dashes.
      expect(
        within(screen.getByTestId('ve-launcher-schedule')).getByRole('button')
      ).not.toHaveClass('ring-2');
      const lit = screen
        .getAllByTestId('ve-launcher-edge')
        .filter((edge) => edge.getAttribute('data-active') === 'true')
        .filter((edge) => edge.querySelector('path[data-flow-edge-path]'));
      expect(lit.length).toBeGreaterThan(0);
      for (const edge of lit) {
        const path = edge.querySelector<SVGPathElement>(
          'path[data-flow-edge-path]'
        )!;
        expect(path.style.strokeDasharray).toBe('6 4');
        expect(path.style.stroke).toBe('var(--primary)');
      }
    });

    it('lights the dashes on hover and focus, never a solid ring', () => {
      renderCanvas({ launchers });
      expect(rect().getAttribute('class')).toContain(
        'group-hover:stroke-primary'
      );
      expect(rect().getAttribute('class')).toContain(
        'group-focus-visible:stroke-primary'
      );
      const button = within(
        screen.getByTestId('ve-launcher-schedule')
      ).getByRole('button');
      expect(button).toHaveClass('group');
      expect(button.className).not.toContain('focus-visible:ring');
    });

    it('draws a set up launcher solid', () => {
      renderCanvas({ launchers });
      expect(
        within(screen.getByTestId('ve-launcher-webhook')).queryByTestId(
          've-launcher-outline'
        )
      ).toBeNull();
    });
  });

  it('draws no launcher on an agent graph', () => {
    const agent = {
      nodes: [
        {
          key: 'agent',
          label: 'agent',
          kind: 'agent' as const,
          lane: 'main' as const,
          issues: { errors: 0, warnings: 0 },
        },
      ],
      edges: [],
      editableEdges: false,
    };
    renderCanvas({ graph: agent, launchers });
    expect(screen.queryByTestId('ve-launcher-manual')).toBeNull();
  });
});

describe('VisualCanvas ghost step', () => {
  const ghostKey = 'ghost:new';
  const look = {
    title: 'HTTP request',
    action: 'http.request',
    kind: 'action' as const,
  };

  it('draws no ghost without the prop', () => {
    renderCanvas();
    expect(screen.queryByTestId('ve-canvas-ghost')).toBeNull();
  });

  it('draws a generic dashed card with a dashed edge from the step', () => {
    renderCanvas({
      selected: 'steps[0]',
      ghost: { target: { mode: 'after' }, look: null },
    });
    const ghost = screen.getByTestId('ve-canvas-ghost');
    expect(ghost).toHaveAttribute('data-ghost', 'new');
    expect(ghost).toHaveClass('border-dashed');
    expect(ghost).toHaveTextContent('New step');
    expect(screen.getAllByTestId('ve-canvas-ghost-edge')).toHaveLength(1);
    // The real steps stay.
    for (const node of graph.nodes) {
      expect(nodeCard(node.key)).toBeInTheDocument();
    }
  });

  it('shows the choice of the list and updates it in place', () => {
    const props: VisualCanvasProps = {
      graph,
      direction: 'LR',
      selected: null,
      frozen: false,
      readOnly: false,
      catalog: catalogSample,
      onSelect: vi.fn(),
      onEdit: vi.fn(),
      onCommand: vi.fn(),
      ghost: { target: { mode: 'after' }, look: null },
    };
    const ui = (p: VisualCanvasProps) => (
      <UserPreferencesProvider>
        <VisualCanvas {...p} />
      </UserPreferencesProvider>
    );
    const { rerender } = render(ui(props));
    const before = screen
      .getByTestId('ve-canvas-ghost')
      .closest<HTMLElement>('[data-flow-node]')!.style.transform;
    rerender(ui({ ...props, ghost: { target: { mode: 'after' }, look } }));
    const ghost = screen.getByTestId('ve-canvas-ghost');
    expect(ghost).toHaveAttribute('data-ghost', 'http.request');
    expect(ghost).toHaveTextContent('HTTP request');
    // A hover does not move the nodes.
    expect(
      ghost.closest<HTMLElement>('[data-flow-node]')!.style.transform
    ).toBe(before);
    rerender(ui({ ...props, ghost: null }));
    expect(screen.queryByTestId('ve-canvas-ghost')).toBeNull();
  });

  it('hides the link that the ghost replaces on an insert', () => {
    const edgeId = 'depends:steps[0]->steps[1]';
    expect(graph.edges.some((edge) => edge.id === edgeId)).toBe(true);
    renderCanvas({
      ghost: { target: { mode: 'insert', edgeId }, look },
    });
    // Source -> ghost and ghost -> target replace the edge.
    expect(screen.getAllByTestId('ve-canvas-ghost-edge')).toHaveLength(2);
  });

  it('is not selectable and has no menu or inspector', () => {
    const { props } = renderCanvas({
      ghost: { target: { mode: 'after' }, look },
    });
    const ghost = screen.getByTestId('ve-canvas-ghost');
    fireEvent.click(ghost);
    fireEvent.doubleClick(ghost);
    fireEvent.contextMenu(ghost);
    expect(props.onSelect).not.toHaveBeenCalled();
    expect(props.onCommand).not.toHaveBeenCalled();
    expect(screen.queryByRole('menu')).toBeNull();
    expect(ghost).toHaveAttribute('aria-hidden', 'true');
    expect(ghostKey).toBe('ghost:new');
  });

  it('shows only the icon in the simplified mode', async () => {
    window.localStorage.setItem(CANVAS_DETAILS_KEY, '0');
    renderCanvas({ ghost: { target: { mode: 'after' }, look } });
    const ghost = screen.getByTestId('ve-canvas-ghost');
    expect(ghost).toHaveClass('w-14');
    expect(ghost).not.toHaveTextContent('HTTP request');
    window.localStorage.removeItem(CANVAS_DETAILS_KEY);
  });

  it('draws no ghost on a read-only or frozen canvas', () => {
    renderCanvas({
      readOnly: true,
      ghost: { target: { mode: 'after' }, look },
    });
    expect(screen.queryByTestId('ve-canvas-ghost')).toBeNull();
  });
});

describe('VisualCanvas AI slots', () => {
  const agentModel = makeModel([
    makeStep({
      key: 'steps[0]',
      explicitName: 'ask',
      kind: 'action',
      action: 'agent.run',
      value: {
        name: 'ask',
        action: 'agent.run',
        with: { provider: 'claude', connection: 'main', model: 'opus' },
      },
    }),
  ]);
  const agentGraph = buildCanvasGraph({
    model: agentModel,
    names: makeNames(agentModel),
    issues: { byStep: {}, dag: [] },
  });

  it('opens the Model section from the Model node', () => {
    const { props } = renderCanvas({ graph: agentGraph });
    fireEvent.click(screen.getByRole('button', { name: 'Model: opus, main' }));
    expect(props.onCommand).toHaveBeenCalledWith({
      kind: 'openInspector',
      step: 'steps[0]',
      focus: 'with.model',
    });
  });

  it('opens the add control of an empty slot from its "+"', () => {
    const { props } = renderCanvas({ graph: agentGraph });
    fireEvent.click(screen.getByRole('button', { name: 'Add a skill to ask' }));
    expect(props.onCommand).toHaveBeenCalledWith({
      kind: 'openInspector',
      step: 'steps[0]',
      focus: 'with.skills',
    });
    fireEvent.click(screen.getByRole('button', { name: 'Add a tool to ask' }));
    expect(props.onCommand).toHaveBeenLastCalledWith({
      kind: 'openInspector',
      step: 'steps[0]',
      focus: 'with.dags',
    });
  });

  it('draws the Model node without "+" in a read-only view', () => {
    renderCanvas({ graph: agentGraph, readOnly: true });
    expect(
      screen.getByRole('button', { name: 'Model: opus, main' })
    ).toBeInTheDocument();
    expect(document.querySelector('[data-shape="add"]')).toBeNull();
    expect(screen.queryByRole('button', { name: /^Add a / })).toBeNull();
  });

  // A YAML error freezes the last valid graph: its "+" keep their place and
  // open nothing.
  it('disables the "+" of a frozen canvas', () => {
    const { props } = renderCanvas({ graph: agentGraph, frozen: true });
    const add = screen.getByRole('button', { name: 'Add a tool to ask' });
    expect(add).toBeDisabled();
    fireEvent.click(add);
    expect(props.onCommand).not.toHaveBeenCalled();
  });

  // The Model link ends at the round icon and never crosses its text: top to
  // bottom at the side of the icon, left to right under it, where the text
  // sits over the icon.
  it('ends the Model link at its icon', () => {
    const key = 'slot:steps[0]:model';
    const end = () => {
      const d = document
        .getElementById(`${key}>link`)!
        .getAttribute('d')!
        .split(/[ ,]/)
        .map(Number);
      const at = /translate\((-?[\d.]+)px, (-?[\d.]+)px\)/.exec(
        nodeWrapper(key).style.transform
      )!;
      return {
        x: d[d.length - 2]! - Number(at[1]),
        y: d[d.length - 1]! - Number(at[2]),
      };
    };
    const { rerender, props } = renderCanvas({ graph: agentGraph });
    expect(end()).toEqual({ x: SUB_LEAF_WIDTH / 2, y: SUB_LEAF_HEIGHT });
    expect(nodeCard(key).lastElementChild).toBe(
      screen.getByTestId('ve-model-icon')
    );

    rerender(
      <UserPreferencesProvider>
        <VisualCanvas {...props} direction="TB" />
      </UserPreferencesProvider>
    );
    expect(end()).toEqual({
      x: (SUB_LEAF_WIDTH + SUB_ICON_SIZE) / 2,
      y: SUB_ICON_SIZE / 2,
    });
    expect(nodeCard(key).firstElementChild).toBe(
      screen.getByTestId('ve-model-icon')
    );
  });

  /** A graph of one agent step `ask` with these keys in its `with`. */
  function askGraph(values: Record<string, unknown>) {
    const model = makeModel([
      makeStep({
        key: 'steps[0]',
        explicitName: 'ask',
        kind: 'action',
        action: 'agent.run',
        value: {
          name: 'ask',
          action: 'agent.run',
          with: { provider: 'claude', ...values },
        },
      }),
    ]);
    return buildCanvasGraph({
      model,
      names: makeNames(model),
      issues: { byStep: {}, dag: [] },
    });
  }

  const toolGraph = askGraph({
    dags: [{ name: 'lookup' }],
    mcp_servers: ['github'],
    tools: { builtin: { read: true } },
    skills: ['review'],
  });

  const opened = (focus: string) => ({
    kind: 'openInspector',
    step: 'steps[0]',
    focus,
  });

  // Spec 090 UI contract: one label for each kind of tool.
  it('lists the tools by kind and opens the form at a row', () => {
    const { props } = renderCanvas({ graph: toolGraph });
    const tools = screen.getByRole('group', { name: 'Tools of ask' });
    expect(
      within(tools)
        .getAllByTestId('ve-slot-heading')
        .map((heading) => heading.textContent)
    ).toEqual(['DAG', 'MCP', 'Built-in']);
    fireEvent.click(within(tools).getByRole('button', { name: 'github' }));
    expect(props.onCommand).toHaveBeenLastCalledWith(
      opened('with.mcp_servers[0]')
    );
    fireEvent.click(within(tools).getByRole('button', { name: 'read' }));
    expect(props.onCommand).toHaveBeenLastCalledWith(
      opened('with.tools.builtin.read')
    );

    const skills = screen.getByRole('group', { name: 'Skills of ask' });
    expect(within(skills).queryByTestId('ve-slot-heading')).toBeNull();
    fireEvent.click(within(skills).getByRole('button', { name: 'review' }));
    expect(props.onCommand).toHaveBeenLastCalledWith(opened('with.skills[0]'));
    expect(document.querySelector('[data-shape="add"]')).toBeNull();
  });

  it('shows the label of a single kind in the header', () => {
    renderCanvas({ graph: askGraph({ dags: [{ name: 'lookup' }] }) });
    const tools = screen.getByRole('group', { name: 'Tools of ask' });
    expect(within(tools).queryByTestId('ve-slot-heading')).toBeNull();
    expect(within(tools).getByText('DAG')).toBeInTheDocument();
  });

  it('opens the first entry it does not list from "+N more"', () => {
    const names = ['a', 'b', 'c', 'd', 'e', 'f', 'g'];
    const { props } = renderCanvas({ graph: askGraph({ skills: names }) });
    const skills = screen.getByRole('group', { name: 'Skills of ask' });
    expect(within(skills).getAllByTestId('ve-slot-row')).toHaveLength(5);
    expect(within(skills).getByTestId('ve-slot-count')).toHaveTextContent('7');
    fireEvent.click(within(skills).getByRole('button', { name: '+2 more' }));
    expect(props.onCommand).toHaveBeenLastCalledWith(opened('with.skills[5]'));
  });

  it('marks an agent step that runs with the sandbox', () => {
    const { unmount } = renderCanvas({ graph: askGraph({ sandbox: true }) });
    expect(
      screen.getByRole('img', { name: 'Runs in the sandbox' })
    ).toBeInTheDocument();
    unmount();
    renderCanvas({ graph: agentGraph });
    expect(screen.queryByTestId('ve-node-sandbox')).toBeNull();
  });

  // The run view opens the read-only form of the step at the row.
  it('draws the same cards in a read-only view', () => {
    const { props } = renderCanvas({ graph: toolGraph, readOnly: true });
    const tools = screen.getByRole('group', { name: 'Tools of ask' });
    fireEvent.click(within(tools).getByRole('button', { name: 'lookup' }));
    expect(props.onCommand).toHaveBeenLastCalledWith(opened('with.dags[0]'));
    expect(
      screen.getByRole('group', { name: 'Skills of ask' })
    ).toBeInTheDocument();
  });

  // A frozen view of a run is frozen too.
  it.each([
    ['edit', false],
    ['run', true],
  ])('keeps the cards of a frozen %s view and opens nothing', (_, readOnly) => {
    const { props, unmount } = renderCanvas({
      graph: toolGraph,
      frozen: true,
      readOnly,
    });
    const row = within(
      screen.getByRole('group', { name: 'Tools of ask' })
    ).getByRole('button', { name: 'lookup' });
    expect(row).toBeDisabled();
    fireEvent.click(row);
    unmount();

    window.localStorage.setItem(CANVAS_DETAILS_KEY, '0');
    try {
      renderCanvas({ ...props, graph: toolGraph });
      const tile = screen.getByRole('button', { name: 'Tools of ask' });
      expect(tile).toBeDisabled();
      fireEvent.click(tile);
    } finally {
      window.localStorage.removeItem(CANVAS_DETAILS_KEY);
    }
    expect(props.onCommand).not.toHaveBeenCalled();
  });

  it('shows no raw value of an MCP entry that is not a connection', () => {
    renderCanvas({
      graph: askGraph({ mcp_servers: ['https://u:secret@h/mcp'] }),
    });
    const tools = screen.getByRole('group', { name: 'Tools of ask' });
    expect(tools.outerHTML).not.toContain('secret');
    expect(
      within(tools).getByRole('button', { name: 'Edit this in YAML' })
    ).toBeEnabled();
  });

  // A card that gets a line on a mounted canvas is laid out again: the
  // Skills card keeps clear of the Tools card under it.
  it('lays out a card again when it grows', () => {
    const top = (key: string) =>
      Number(
        /translate\((-?[\d.]+)px, (-?[\d.]+)px\)/.exec(
          nodeWrapper(key).style.transform
        )![2]
      );
    const skills = 'slot:steps[0]:skills';
    const tools = 'slot:steps[0]:tools';
    const graphWith = (names: string[]) =>
      askGraph({ dags: [{ name: 'lookup' }], skills: names });
    const { rerender, props } = renderCanvas({
      graph: graphWith(['a']),
      direction: 'TB',
    });
    const gap = top(tools) - top(skills);

    rerender(
      <UserPreferencesProvider>
        <VisualCanvas {...props} graph={graphWith(['a', 'b'])} />
      </UserPreferencesProvider>
    );
    expect(top(tools) - top(skills)).toBe(gap + SLOT_CARD_LINE);
  });

  // On a canvas of a run, node keys are step names.
  it('keeps the gestures of a step named like a sub-node', () => {
    const { props } = renderCanvas({
      graph: {
        nodes: [
          {
            key: 'slot:prepare',
            label: 'slot:prepare',
            kind: 'run',
            lane: 'main',
            issues: { errors: 0, warnings: 0 },
          },
        ],
        edges: [],
        editableEdges: true,
      },
    });
    fireEvent.click(nodeCard('slot:prepare'));
    expect(props.onSelect).toHaveBeenLastCalledWith('slot:prepare');
    fireEvent.doubleClick(nodeCard('slot:prepare'));
    expect(props.onCommand).toHaveBeenCalledWith({
      kind: 'openInspector',
      step: 'slot:prepare',
    });
    expect(fireEvent.contextMenu(nodeCard('slot:prepare'))).toBe(false);
    expect(screen.getByRole('menu')).toBeInTheDocument();
  });
});
