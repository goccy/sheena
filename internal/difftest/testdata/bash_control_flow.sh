# Pure bash: arithmetic, loops, parameter expansion, case. No coreutils at all,
# so this is a parser/interpreter parity check.
total=0
for i in 1 2 3 4 5; do
  total=$((total + i))
done
echo "sum=$total"
name="sheena.tar.gz"
echo "base=${name%%.*} ext=${name##*.}"
for x in cat dog fish; do
  case "$x" in
    cat) echo "$x meows" ;;
    dog) echo "$x barks" ;;
    *)   echo "$x is quiet" ;;
  esac
done
