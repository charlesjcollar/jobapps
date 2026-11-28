import { useEffect, useRef, useState, type FormEvent } from "react";
import { addJob, listCompanies } from "../api";
import { STATUSES, STATUS_LABELS, type Job, type JobStatus } from "../types";

interface Props {
  onClose: () => void;
  onAdded: (job: Job) => void;
}

const EMPTY = {
  companyName: "",
  jobTitle: "",
  link: "",
  postingId: "",
  status: "APPLIED" as JobStatus,
  postedDate: "",
  location: "",
  salaryRange: "",
  notes: "",
};

/** Form for a job entered by hand, for companies no plugin can scan. */
export default function AddJobModal({ onClose, onAdded }: Props) {
  const [form, setForm] = useState(EMPTY);
  const [companies, setCompanies] = useState<string[]>([]);
  const [saving, setSaving] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const firstField = useRef<HTMLInputElement>(null);

  useEffect(() => {
    firstField.current?.focus();
    // Suggestions only; the form works without them.
    listCompanies().then(setCompanies, () => {});
  }, []);

  useEffect(() => {
    const onKey = (e: KeyboardEvent) => e.key === "Escape" && !saving && onClose();
    window.addEventListener("keydown", onKey);
    return () => window.removeEventListener("keydown", onKey);
  }, [onClose, saving]);

  const set = (field: keyof typeof EMPTY) => (e: { target: { value: string } }) =>
    setForm((f) => ({ ...f, [field]: e.target.value }));

  const submit = async (e: FormEvent) => {
    e.preventDefault();
    setSaving(true);
    setError(null);
    try {
      const job = await addJob({ ...form, postedDate: form.postedDate || null });
      onAdded(job);
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
      setSaving(false);
    }
  };

  return (
    <div className="modal-backdrop">
      <form className="modal job-form" role="dialog" aria-modal="true" aria-labelledby="add-job-title" onSubmit={submit}>
        <h2 id="add-job-title">Add a job</h2>
        <p className="muted form-intro">For companies that can't be scanned. Saved like any scanned job.</p>

        <div className="form-grid">
          <label>
            Company <span className="required">*</span>
            <input ref={firstField} required list="company-names" value={form.companyName} onChange={set("companyName")} />
            <datalist id="company-names">
              {companies.map((c) => (
                <option key={c} value={c} />
              ))}
            </datalist>
          </label>
          <label>
            Job title <span className="required">*</span>
            <input required value={form.jobTitle} onChange={set("jobTitle")} />
          </label>
          <label className="wide">
            Link
            <input type="url" placeholder="https://" value={form.link} onChange={set("link")} />
          </label>
          <label>
            Posting ID
            <input className="mono" value={form.postingId} onChange={set("postingId")} />
            <small className="muted">The company's ID from the posting, if it has one. Blank makes a placeholder.</small>
          </label>
          <label>
            Status
            <select value={form.status} onChange={set("status")}>
              {STATUSES.map((s) => (
                <option key={s} value={s}>
                  {STATUS_LABELS[s]}
                </option>
              ))}
            </select>
          </label>
          <label>
            Posted date
            <input type="date" value={form.postedDate} onChange={set("postedDate")} />
          </label>
          <label>
            Location
            <input placeholder="e.g. Remote (US)" value={form.location} onChange={set("location")} />
          </label>
          <label>
            Salary range
            <input placeholder="e.g. $150k–$190k" value={form.salaryRange} onChange={set("salaryRange")} />
          </label>
          <label className="wide">
            Notes
            <textarea rows={3} value={form.notes} onChange={set("notes")} />
          </label>
        </div>

        {error && <div className="banner error form-error">Couldn't save: {error}</div>}

        <footer>
          <button type="button" className="button" onClick={onClose} disabled={saving}>
            Cancel
          </button>
          <button type="submit" className="button primary" disabled={saving}>
            {saving ? "Saving…" : "Add job"}
          </button>
        </footer>
      </form>
    </div>
  );
}
