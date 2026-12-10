#!/bin/sh
# A fake agent CLI: it records each prompt it gets and the content of the
# failed check output file the prompt names.
printf '%s\n' "$1" >> prompts.txt
file=$(printf '%s\n' "$1" | sed -n 's/^.*Last output: //p')
if [ -n "$file" ]; then
  cat "$file" >> prompts.txt
fi
printf '%s\n' '---' >> prompts.txt
