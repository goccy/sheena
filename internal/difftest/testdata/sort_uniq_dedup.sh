# Sorting and de-duplication. C locale keeps sort order deterministic.
printf 'banana\napple\ncherry\napple\nbanana\napple\n' | sort | uniq
