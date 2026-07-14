# sed stream substitution, global and anchored.
printf 'foo=1\nbar=2\nfoo=3\n' | sed 's/foo/FOO/'
printf 'a a a\n' | sed 's/a/b/g'
