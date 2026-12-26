// Outpost live preview frame. It runs in a sandboxed iframe (opaque origin: no cookies,
// no access to the controller's pages) with a CSP that blocks all network requests.
// The parent page posts one message, {kind: html | page | mermaid, ...}, and this page shows it:
// a whole HTML document is written in place; Mermaid source is drawn with the bundled
// Mermaid library (mermaid.min.js, loaded only for diagrams).
(function () {
  var shown = false;

  // The policy stops the requests a page can make, but two things are known to be outside it: peer connections (WebRTC
  // asks a server of the page's choosing for a route), and a frame inside the page, which starts with all of
  // the browser's own objects again. So before any page text is shown: peer connections are taken away, and a
  // frame is removed as soon as it is put in, which is before it can load anything or run a script (a page
  // cannot reach into a frame here: both have their own origin). Everything below uses the browser's
  // functions as they were when this file started, so a page that replaces them changes nothing.
  var apply = Reflect.apply, defProp = Object.defineProperty, getDesc = Object.getOwnPropertyDescriptor;
  var docOpen = document.open, docWrite = document.write, docClose = document.close;
  var docAll = Document.prototype.querySelectorAll, partAll = DocumentFragment.prototype.querySelectorAll;
  var listLen = getDesc(NodeList.prototype, 'length').get, removeEl = Element.prototype.remove;
  var attachShadow = Element.prototype.attachShadow, Observer = window.MutationObserver, observe = Observer.prototype.observe;
  var replace = String.prototype.replace, addHTML = Element.prototype.insertAdjacentHTML;
  var curScript = getDesc(Document.prototype, 'currentScript').get;
  var create = Object.create, freeze = Object.freeze, ownNames = Object.getOwnPropertyNames;
  // Objects this file hands to the browser or keeps things in have no prototype, so nothing a page puts on
  // Object.prototype or Array.prototype shows through them.
  function bare(from) {
    var o = create(null), keys = ownNames(from);
    for (var i = 0; i < keys.length; i++) o[keys[i]] = from[keys[i]];
    return o;
  }
  var FRAMES = 'iframe,frame,object,embed,fencedframe,portal', WATCH = freeze(bare({ childList: true, subtree: true }));
  var roots = create(null), rootCount = 0;
  function clear(list) {
    for (var i = apply(listLen, list, []) - 1; i >= 0; i--) apply(removeEl, list[i], []);
  }
  function sweep() {
    clear(apply(docAll, document, [FRAMES]));
    for (var i = 0; i < rootCount; i++) clear(apply(partAll, roots[i], [FRAMES]));
  }
  var watcher = new Observer(sweep);
  function fixed(obj, name, value) {
    try { defProp(obj, name, bare({ value: value, writable: false, configurable: false, enumerable: false })); } catch (e) { }
  }
  function gone(obj, name) {
    try { delete obj[name]; } catch (e) { }
    if (name in obj) fixed(obj, name, undefined);
  }
  // A shadow tree is not seen from the document, so each one made is watched too. One written as markup
  // (a template with shadowrootmode) could be closed to this file: that attribute is renamed in the page,
  // and the calls that read it from a string are taken away.
  function noShadowMarkup(html) { return apply(replace, String(html), [/shadowrootmode/gi, 'data-shadowrootmode']); }
  // A page's own document.write does not feed the text the browser is still reading (that could finish a
  // tag this file never saw whole): what it writes is put in as markup of its own, in front of the script.
  function pageWrite() {
    var text = '';
    for (var i = 0; i < arguments.length; i++) text += String(arguments[i]);
    var at = apply(curScript, document, []) || document.body;
    if (at) apply(addHTML, at, [at === document.body ? 'beforeend' : 'beforebegin', text]);
  }
  function lock() {
    var names = ['RTCPeerConnection', 'webkitRTCPeerConnection', 'mozRTCPeerConnection', 'RTCDataChannel', 'RTCSessionDescription', 'RTCIceCandidate', 'WebTransport'];
    for (var i = 0; i < names.length; i++) gone(window, names[i]);
    fixed(Element.prototype, 'attachShadow', function attachShadow_(init) {
      // Only the plain choices are passed on: a tree that can be cloned would make a second one this file never sees.
      var o = create(null), given = Object(init);
      o.mode = given.mode === 'closed' ? 'closed' : 'open';
      o.delegatesFocus = !!given.delegatesFocus;
      o.slotAssignment = given.slotAssignment === 'manual' ? 'manual' : 'named';
      o.clonable = false;
      var root = apply(attachShadow, this, [o]);
      roots[rootCount++] = root;
      apply(observe, watcher, [root, WATCH]);
      return root;
    });
    // Calls that read markup with shadow trees in it from a string (setHTMLUnsafe, parseHTMLUnsafe and their kin).
    var holders = [Element.prototype, ShadowRoot.prototype, Document.prototype, DocumentFragment.prototype, Document, Element];
    for (var h = 0; h < holders.length; h++) {
      var props = ownNames(holders[h]);
      for (var n = 0; n < props.length; n++) if (/HTMLUnsafe$/.test(props[n])) gone(holders[h], props[n]);
    }
    fixed(Document.prototype, 'write', pageWrite);
    fixed(Document.prototype, 'writeln', function writeln() { apply(pageWrite, this, arguments); apply(pageWrite, this, ['\n']); });
    fixed(Document.prototype, 'open', function open() { return document; }); // the page is already open; starting over would drop the watch
    apply(observe, watcher, [document, WATCH]);
  }
  lock();
  function write(html) {
    apply(docOpen, document, []);
    apply(observe, watcher, [document, WATCH]); // again: the document was emptied
    apply(docWrite, document, [noShadowMarkup(html)]);
    apply(docClose, document, []);
    sweep();
  }
  function fail(msg) {
    var p = document.createElement('pre');
    p.textContent = msg;
    p.style.cssText = 'color:#c0392b;font:13px/1.5 ui-monospace,monospace;white-space:pre-wrap;padding:16px';
    document.body.appendChild(p);
  }
  function mermaidDraw(code, dark) {
    document.body.style.cssText = 'margin:0;padding:16px;background:' + (dark ? '#1b1c20' : '#fff') + ';display:flex;justify-content:center';
    var s = document.createElement('script');
    s.src = 'mermaid.js';
    s.onerror = function () { fail('Could not load the diagram library.'); };
    s.onload = function () {
      try {
        window.mermaid.initialize({ startOnLoad: false, securityLevel: 'strict', theme: dark ? 'dark' : 'default' });
        window.mermaid.render('outpost-diagram', code).then(function (r) {
          var d = document.createElement('div');
          d.innerHTML = r.svg;
          document.body.appendChild(d);
        }, function (e) { fail('This diagram has an error:\n' + (e && e.message ? e.message : e)); });
      } catch (e) { fail(String(e)); }
    };
    document.head.appendChild(s);
  }
  window.addEventListener('message', function (e) {
    if (e.source !== window.parent || shown) return;
    var d = e.data || {};
    shown = true;
    if (d.kind === 'mermaid') mermaidDraw(String(d.code || ''), !!d.dark);
    else if (d.kind === 'page') write('<!doctype html><meta charset="utf-8"><style>' + String(d.css || '') + '</style>' + String(d.body || ''));
    else write(String(d.html || ''));
  });
  window.parent.postMessage({ outpostPreview: 'ready' }, '*');
})();
