---
title: Fifteen more built-in skills, and skill files in Run code
status: Built; untested with real models and on the real cluster
size: M
release: 1.0
e2e: skills.py
manual: How well real local models follow each skill can only be judged with real models; unit tests cover parsing, the shortlist, the files reaching Run code and office.py writing valid files.
---
Mark approved (2026-12-17) fifteen built-in skills next to `image-generation` and `3d-modeling`: office-documents, data-and-charts, diagrams, web-page, code-review, research-report, git-ci-helper, cluster-troubleshooter, write-and-summarize, spreadsheet-formulas, shell-scripting, home-lab-helper (no lab specifics), translate, study-and-explain and meeting-notes. Texts in `cmd/outpost/skills_builtin/`, looked over by Fable. A loaded or picked skill's other files are now in `skills/<name>/` of each Run code program of that answer (`codeRunner.skillIn`, `skillTools.runFiles`, `pickedSkillRunFiles`), so office-documents imports its standard-library `office.py` (docx, xlsx, pptx) instead of pasting it. The ＋ menu keeps only the image and 3D built-ins plus the person's own and shared skills; all are in the `/` list, and the Skills page lists Yours and Shared before Built in. Untested: real models, real Microsoft Office opening office.py files (LibreOffice and Outpost's own check pass), the real cluster, Firefox, Safari, phones. Lab live run 16 found that the shortlist, which the 17 built-ins now always trigger, sat in the system message and changed every turn, so a follow-up reused only about 1,000 of 9,000 cached tokens; it now goes in front of the newest message (`skillTools.front`), and ties favour the person's own skills.
