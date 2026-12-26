// Löschen fragt einmal nach: form[data-frage] öffnet den Dialog aus basis.css.
document.querySelectorAll("form[data-frage]").forEach((f) => {
  let ja = false;
  f.addEventListener("submit", (e) => {
    if (ja) return;
    e.preventDefault();
    const knopf = e.submitter, d = document.createElement("dialog");
    d.className = "dialog";
    d.innerHTML = '<h2 id="frage"></h2><div class="knopfgruppe"><button type="button">Abbrechen</button><button type="button" class="gefahr voll"></button></div>';
    d.setAttribute("aria-labelledby", "frage");
    d.querySelector("h2").textContent = f.dataset.frage;
    const [nein, los] = d.querySelectorAll("button");
    los.textContent = knopf?.textContent || "Löschen";
    nein.addEventListener("click", () => d.close());
    los.addEventListener("click", () => {
      d.close();
      ja = true;
      f.requestSubmit(knopf); // der Knopf trägt bei manchen Formularen die Aktion
      ja = false;
    });
    d.addEventListener("close", () => d.remove());
    document.body.append(d);
    d.showModal();
  });
});
