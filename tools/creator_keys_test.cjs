"use strict";

const test = require("node:test");
const assert = require("node:assert/strict");
const { controlKeepsKey, keyChoice, keyText, storedKeyText } = require("../web/static/js/creator.js");

function press(key, modifiers) {
  return Object.assign({ key, ctrlKey: false, metaKey: false, altKey: false, shiftKey: false }, modifiers);
}

test("a captured shortcut can be loaded again", function () {
  assert.equal(keyText(press("b")), "b");
  assert.equal(storedKeyText(keyText(press("b"))), true);
  assert.deepEqual(keyChoice(press("é")), { text: "", reason: "cannot-store" });
});

test("Tab is reserved always; Enter and Space unless Ctrl or Alt is held", function () {
  [{}, { shiftKey: true }, { ctrlKey: true }, { altKey: true }].forEach(function (modifiers) {
    assert.equal(keyChoice(press("Tab", modifiers)).reason, "reserved", "Tab " + JSON.stringify(modifiers));
  });
  ["Enter", " "].forEach(function (key) {
    [{}, { shiftKey: true }].forEach(function (modifiers) {
      assert.equal(keyChoice(press(key, modifiers)).reason, "reserved", key + " " + JSON.stringify(modifiers));
    });
  });
  assert.deepEqual(keyChoice(press("Enter", { ctrlKey: true })), { text: "mod+enter", reason: "" });
  assert.deepEqual(keyChoice(press(" ", { altKey: true })), { text: "alt+space", reason: "" });
  // A button keeps plain Enter, and Ctrl+Enter still reaches the painter
  // when a button has the keyboard.
  const button = { tagName: "BUTTON" };
  assert.equal(controlKeepsKey(press("Enter"), button, "enter"), true);
  assert.equal(controlKeepsKey(press("Enter", { ctrlKey: true }), button, "mod+enter"), false);
});

test("a range keeps arrow keys with modifiers", function () {
  const slider = { tagName: "INPUT", type: "range" };
  [
    press("ArrowLeft"),
    press("ArrowLeft", { shiftKey: true }),
    press("ArrowRight", { ctrlKey: true }),
    press("Home", { altKey: true }),
  ].forEach(function (event) {
    assert.equal(controlKeepsKey(event, slider, keyText(event)), true);
  });
});
