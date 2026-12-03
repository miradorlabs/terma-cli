# >>> terma launch copilot >>>
# Runs copilot through terma, which adds its telemetry settings; without terma it runs as before.
if not functions -q copilot
    function copilot
        if command -q terma
            terma launch copilot -- $argv
        else
            command copilot $argv
        end
    end
end
# <<< terma launch copilot <<<
