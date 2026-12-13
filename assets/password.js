
(function () {
  var mode = document.body.getAttribute('data-mode') || 'change';
  var form = document.getElementById('form');
  var msg = document.getElementById('msg');
  var intro = document.getElementById('intro');
  var button = document.getElementById('save');
  var currentWrap = document.getElementById('current-wrap');
  var current = document.getElementById('current');

  var changing = mode !== 'first';
  currentWrap.hidden = !changing;
  intro.textContent = mode === 'first'
    ? 'This is the first sign-in, so the password is still the default one. Choose a new password to continue.'
    : 'Change the password for the web UI. Enter the current one first.';

  // Each eye only switches masking: it never clears or changes the typed value.
  Array.prototype.forEach.call(document.querySelectorAll('[data-eye]'), function (eye) {
    eye.addEventListener('click', function () {
      var input = document.getElementById(eye.getAttribute('data-eye'));
      var show = input.type === 'password';
      input.type = show ? 'text' : 'password';
      eye.classList.toggle('on', show);
      eye.title = show ? 'Hide the password' : 'Show the password';
    });
  });

  function show(text, cls) {
    msg.textContent = text;
    msg.className = 'msg' + (cls ? ' ' + cls : '');
  }

  form.addEventListener('submit', function (event) {
    event.preventDefault();
    var next = document.getElementById('new').value;
    var again = document.getElementById('confirm').value;

    if (changing && current.value === '') {
      show('Enter the current password.', 'bad');
      current.focus();
      return;
    }
    if (next !== again) { show('The two passwords are not the same.', 'bad'); return; }
    if (next.length < 12) { show('Use at least 12 characters.', 'bad'); return; }
    var kinds = [/[a-z]/, /[A-Z]/, /[0-9]/, /[^A-Za-z0-9]/].filter(function (re) { return re.test(next); });
    if (kinds.length < 4) {
      show('Include upper case, lower case, a digit and a symbol.', 'bad');
      return;
    }

    button.disabled = true;
    show('Saving…');

    var payload = { new: next, confirm: again };
    if (changing) { payload.current = current.value; }

    fetch('/password', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json', 'X-Requested-With': 'xtrachain' },
      body: JSON.stringify(payload)
    }).then(function (response) {
      return response.json().catch(function () { return {}; })
        .then(function (data) { return { status: response.status, data: data }; });
    }).then(function (result) {
      if (result.status === 200) {
        form.reset();
        show(result.data.message || 'Password changed.', 'ok');
        button.disabled = true;
        // The session survives the change, so this goes straight back to the UI
        // instead of asking the browser for credentials it does not have.
        window.location = (result.data && result.data.redirect) || '/';
        return;
      }
      button.disabled = false;
      show((result.data && result.data.error) || 'Could not save the password.', 'bad');
    }).catch(function () {
      button.disabled = false;
      show('Could not reach the server.', 'bad');
    });
  });
})();
