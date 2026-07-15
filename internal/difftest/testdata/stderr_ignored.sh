# difftest: ignore-stderr
# The missing-file diagnostic wording differs across coreutils implementations,
# so stderr is not asserted here; stdout and exit still are.
echo out1
cat missing_file.txt
echo out2
