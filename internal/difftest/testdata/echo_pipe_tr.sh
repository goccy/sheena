# Basic pipeline: echo into tr and cut. Pure text, identical across toolchains.
echo "hello world" | tr 'a-z' 'A-Z'
echo "a:b:c:d" | cut -d: -f2,4
printf 'one\ntwo\nthree\n' | rev
