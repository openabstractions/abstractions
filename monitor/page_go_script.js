// The script of a Panel page as the Go source assembles it, for the page
// tests that run it in node. A Go raw string can splice a quoted constant of
// the credentials package: ` + "a" + strconv.Quote(credentials.Name) + "b" + `.
// pageScript reads the constant from that package's source and joins the parts.
const fs = require('fs'), path = require('path');

// OA_CREDENTIALS_GO_SOURCE names the package folder where the credentials
// repository is a sibling module (a published checkout); the private
// workspace holds it below openabstractions-flat.
const credentials = process.env.OA_CREDENTIALS_GO_SOURCE ||
  path.join(__dirname, '..', 'openabstractions-flat', 'abstraction-credentials', 'go');

function goConstant(name) {
  for (const file of fs.readdirSync(credentials).filter(f => f.endsWith('.go') && !f.endsWith('_test.go'))) {
    const found = fs.readFileSync(path.join(credentials, file), 'utf8').match(new RegExp('const ' + name + ' = ("(?:[^"\\\\]|\\\\.)*")'));
    if (found) return JSON.parse(found[1]);
  }
  throw new Error('credentials constant ' + name + ' not found');
}

function resolve(text) {
  return text.replace(/`\s*\+\s*("(?:[^"\\]|\\.)*")\s*\+\s*strconv\.Quote\(credentials\.(\w+)\)\s*\+\s*("(?:[^"\\]|\\.)*")\s*\+\s*`/g,
    (_, before, name, after) => JSON.parse(before) + JSON.stringify(goConstant(name)) + JSON.parse(after));
}

// The text between <script> and </script> of a page's Go source.
function pageScript(goText) {
  return resolve(goText).split('<script>')[1].split('</script>')[0];
}

module.exports = {pageScript};
