const assert = require("node:assert/strict");
const test = require("node:test");
const { parseShellChain, looksLikeShellLine } = require("../dist/shellChain.js");

test("plain command chains split into their commands and redirect targets", () => {
  assert.deepEqual(parseShellChain("cd build && make -j4"), { commands: [["cd", "build"], ["make", "-j4"]], redirects: [] });
  assert.deepEqual(parseShellChain("grep -n 'a b' src/x.f90 | head -20; echo \"done\""),
    { commands: [["grep", "-n", "a b", "src/x.f90"], ["head", "-20"], ["echo", "done"]], redirects: [] });
  assert.deepEqual(parseShellChain("make 2>&1 | tail -5 > log.txt"), { commands: [["make"], ["tail", "-5"]], redirects: ["log.txt"] });
  assert.deepEqual(parseShellChain("gfortran a.f90 -o a || true"), { commands: [["gfortran", "a.f90", "-o", "a"], ["true"]], redirects: [] });
});

test("anything the policy cannot see through is not a plain chain", () => {
  for (const line of ["ls $(pwd)", "echo `id`", "diff <(ls) x", "make &", "cat <<EOF", "echo $HOME", "echo \"$HOME\"", "ls &&", "| ls", "echo 'open", "a\nb"]) {
    assert.equal(parseShellChain(line), undefined, line);
  }
});

test("operator words in cmd or args mark a shell line", () => {
  assert.equal(looksLikeShellLine(["cd", "build", "&&", "make"]), true);
  assert.equal(looksLikeShellLine(["make", "-j4"]), false);
  assert.equal(looksLikeShellLine(["echo $HOME"]), true);
  assert.equal(looksLikeShellLine(["grep", "-n", "end$", "a|b", "src"]), false);
});
