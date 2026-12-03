# >>> terma launch copilot >>>
# Runs copilot through terma, which adds its telemetry settings; without terma it runs as before.
case "$(command -v copilot 2>/dev/null)" in
/* | "") eval 'copilot() {
  if command -v terma >/dev/null 2>&1; then
    terma launch copilot -- "$@"
  else
    command copilot "$@"
  fi
}' ;;
esac
# <<< terma launch copilot <<<
