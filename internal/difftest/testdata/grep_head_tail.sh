# grep filtering plus head/tail line selection.
printf 'alpha\nbeta\ngamma\ndelta\nepsilon\n' > words.txt
grep -c e words.txt
grep e words.txt | head -n 2
grep e words.txt | tail -n 1
