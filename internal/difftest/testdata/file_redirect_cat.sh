# File creation via redirects, then read back. Relative paths only so the host
# tempdir and the sandbox root are comparable.
mkdir -p sub
printf 'line1\nline2\n' > sub/a.txt
printf 'line3\n' >> sub/a.txt
cat sub/a.txt
echo "---"
sort -r sub/a.txt
