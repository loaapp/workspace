# Colours for a terminal, from when a result was printed in green. Nothing
# calls these any more.
colour_green() { printf '\033[32m%s\033[0m\n' "$1"; }
colour_red() { printf '\033[31m%s\033[0m\n' "$1"; }
