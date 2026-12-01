// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

import userEventOfLibrary, { type Options } from '@testing-library/user-event';

/*
 * user-event with no pause between the inputs of an interaction. By default
 * it waits for a macrotask between inputs, such as between the keys of a
 * typed text, which costs time in every test that types or clicks. A test
 * that needs the pause passes a delay of its own.
 */
const noDelay = { delay: null } satisfies Options;

const lib = userEventOfLibrary;

const userEvent: typeof userEventOfLibrary = {
  ...lib,
  setup: (options) => lib.setup({ ...noDelay, ...options }),
  click: (element, options) => lib.click(element, { ...noDelay, ...options }),
  dblClick: (element, options) =>
    lib.dblClick(element, { ...noDelay, ...options }),
  tripleClick: (element, options) =>
    lib.tripleClick(element, { ...noDelay, ...options }),
  hover: (element, options) => lib.hover(element, { ...noDelay, ...options }),
  unhover: (element, options) =>
    lib.unhover(element, { ...noDelay, ...options }),
  keyboard: (text, options) => lib.keyboard(text, { ...noDelay, ...options }),
  type: (element, text, options) =>
    lib.type(element, text, { ...noDelay, ...options }),
  tab: (options) => lib.tab({ ...noDelay, ...options }),
  pointer: (input, options) => lib.pointer(input, { ...noDelay, ...options }),
  paste: (data, options) => lib.paste(data, { ...noDelay, ...options }),
  selectOptions: (select, values, options) =>
    lib.selectOptions(select, values, { ...noDelay, ...options }),
  deselectOptions: (select, values, options) =>
    lib.deselectOptions(select, values, { ...noDelay, ...options }),
  upload: (element, files, options) =>
    lib.upload(element, files, { ...noDelay, ...options }),
  copy: (options) => lib.copy({ ...noDelay, ...options }),
  cut: (options) => lib.cut({ ...noDelay, ...options }),
};

export default userEvent;
