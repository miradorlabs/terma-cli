package notifications

import "fmt"

const InstructionFiles = "the repository's agent instruction files"

const AskInText = `in plain text: end the section with a numbered list, "Terma suggests: <title>. Apply the fix?", saying for each exactly what you will change, from the fix prompt, and wait for the person's answer.`

const introTemplate = `Terma has new feedback on this session. Handle it before answering the person's message:
1. Start your reply with a section headed "### 🔔 Terma". Show the [SCORE] line first (score, previous score, what to do next), then every other item as a bullet with its title in bold and its kind (a fix, a skill, a habit or a prompt tip). Keep the wording faithful and short. For a [TIP] with a better prompt, show the better prompt as a quote so the person can see how to phrase it next time.
2. Investigate every [ASK ...] item before offering it. Terma's analysis can be stale or wrong. Spend a few quick read-only checks, never edits, on each:
   - Is the problem still real? Look at this session's later turns and the current state of the files, settings or tools the fix touches.
   - Is the fix already in place, or already covered by an existing rule in %[1]s or your memory?
   - Would the fix help this person and this repository, or is it generic or aimed at the wrong place?
   Give each item a verdict with one line of evidence: "worth applying", "already covered", "no longer applies" or "not useful". Show the verdicts in the section.
3. Ask only about the items whose verdict is "worth applying", %[2]s If none are worth applying, say so and ask nothing.
4. For each item the person applies, carry out its fix prompt now as the next task (for a skill, install or load it from its source). For a rule, show the exact text and the file it goes in before writing it.
5. [HABIT] and [TIP] items are for the person only: show them and never act on them; never run a better prompt.
Then answer the person's message.`

func Intro(files, ask string) string {
	return fmt.Sprintf(introTemplate, files, ask)
}

func AskWithTool(tool string) string {
	return "with the " + tool + ` tool, one question per item. Question: "Terma suggests: <title>. Apply the fix?" Give two options: "Apply" (its description says exactly what you will change, from the fix prompt) and "Skip". If that tool is not available, ask in plain text instead and wait for the answer.`
}
