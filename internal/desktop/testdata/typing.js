// Opens a window with a text field that has the keyboard, and a second
// window of the same application that takes the keyboard from it. Prints
// "value:<text>" whenever the field's text changes and "enter" when Return
// is pressed in it, then runs until the test ends the process.
ObjC.import('Cocoa');

function say(line) {
  $.NSFileHandle.fileHandleWithStandardOutput.writeData($(line + '\n').dataUsingEncoding($.NSUTF8StringEncoding));
}

ObjC.registerSubclass({
  name: 'TypingProbe',
  superclass: 'NSObject',
  protocols: ['NSTextFieldDelegate'],
  methods: {
    'controlTextDidChange:': {
      types: ['void', ['id']],
      implementation: function (note) {
        say('value:' + note.object.stringValue.js);
      },
    },
    'entered:': {
      types: ['void', ['id']],
      implementation: function () {
        say('enter');
      },
    },
  },
});

function run() {
  const app = $.NSApplication.sharedApplication;
  app.setActivationPolicy($.NSApplicationActivationPolicyRegular);

  const window = $.NSWindow.alloc.initWithContentRectStyleMaskBackingDefer(
    $.NSMakeRect(1100, 500, 300, 120), $.NSWindowStyleMaskTitled, $.NSBackingStoreBuffered, false);
  window.title = 'dagu-typing-e2e';
  window.releasedWhenClosed = false;
  const field = $.NSTextField.alloc.initWithFrame($.NSMakeRect(20, 40, 260, 24));
  const probe = $.TypingProbe.alloc.init;
  field.delegate = probe;
  field.target = probe;
  field.action = 'entered:';
  window.contentView.addSubview(field);
  window.makeKeyAndOrderFront(null);
  window.makeFirstResponder(field);

  const other = $.NSWindow.alloc.initWithContentRectStyleMaskBackingDefer(
    $.NSMakeRect(1100, 300, 300, 120), $.NSWindowStyleMaskTitled, $.NSBackingStoreBuffered, false);
  other.title = 'dagu-typing-other-e2e';
  other.releasedWhenClosed = false;
  other.makeKeyAndOrderFront(null);

  app.activateIgnoringOtherApps(true);
  app.run;
}
