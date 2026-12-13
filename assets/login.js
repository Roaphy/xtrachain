
(function () {
  var form = document.getElementById('form');
  var msg = document.getElementById('msg');
  var button = document.getElementById('signin');

  function show(text, cls) {
    msg.textContent = text;
    msg.className = 'msg' + (cls ? ' ' + cls : '');
  }

  form.addEventListener('submit', function (event) {
    event.preventDefault();
    var user = document.getElementById('user').value;
    var password = document.getElementById('password').value;

    button.disabled = true;
    show('Signing in…');

    fetch('/login', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json', 'X-Requested-With': 'xtrachain' },
      body: JSON.stringify({ user: user, password: password })
    }).then(function (response) {
      return response.json().catch(function () { return {}; })
        .then(function (data) { return { status: response.status, data: data }; });
    }).then(function (result) {
      if (result.status === 200) {
        window.location = (result.data && result.data.redirect) || '/';
        return;
      }
      button.disabled = false;
      document.getElementById('password').select();
      show((result.data && result.data.error) || 'Could not sign in.', 'bad');
    }).catch(function () {
      button.disabled = false;
      show('Could not reach the server.', 'bad');
    });
  });
})();
