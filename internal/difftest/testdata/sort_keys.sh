# Key-based sorting: field separator (-t), key selection (-k), numeric and
# reverse per-key modifiers.
printf 'carol,30\nalice,10\nbob,20\ndave,10\n' > people.csv
echo "== by name =="
sort -t, -k1 people.csv
echo "== by age numeric =="
sort -t, -k2 -n people.csv
echo "== by age numeric reverse =="
sort -t, -k2,2nr people.csv
